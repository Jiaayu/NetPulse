package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

type server struct {
	db          *store
	boot        int64
	push        func(string, string, string) error
	connected   func() bool
	now         func() int64
	registering chan struct{}
	mu          sync.Mutex
	window      int64
	attempts    map[string]int
	total       int
}

func epoch() int64 { return time.Now().Unix() }
func newServer(db *store) *server {
	return &server{db: db, boot: epoch(), now: epoch, push: send, connected: reachable, registering: make(chan struct{}, 1)}
}

func (s *server) allow(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	minute := s.now() / 60
	if s.attempts == nil || minute != s.window {
		s.attempts = make(map[string]int)
		s.total = 0
		s.window = minute
	}
	if s.total >= 30 || s.attempts[ip] >= 5 {
		return false
	}
	s.attempts[ip]++
	s.total++
	return true
}

var namePattern = regexp.MustCompile(`^[\p{L}\p{N} _【】().-]{1,24}$`)
var hex64 = regexp.MustCompile("^[a-f0-9]{64}$")

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}
func fail(w http.ResponseWriter, err error) {
	log.Printf("database: %v", err)
	reply(w, 500, nil)
}

func (s *server) bind(w http.ResponseWriter, r *http.Request, token string) {
	ip := r.Header.Get("X-Real-IP")
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	if !s.allow(ip) {
		reply(w, 429, nil)
		return
	}
	select {
	case s.registering <- struct{}{}:
		defer func() { <-s.registering }()
	default:
		reply(w, 429, nil)
		return
	}
	if token != "" {
		s.rekey(w, r, token)
		return
	}
	var reg p.Registration
	if json.NewDecoder(r.Body).Decode(&reg) != nil || !(maxKey.MatchString(reg.Key) || legacyKey.MatchString(reg.Key)) || !hex64.MatchString(reg.Binding) || !namePattern.MatchString(reg.Name) || strings.TrimSpace(reg.Name) == "" {
		reply(w, 400, nil)
		return
	}
	if !matchesAddress(reg.Key, reg.PushURL) {
		reply(w, 422, nil)
		return
	}
	hash := mac(s.db.secret, "key/"+reg.Key)
	binding := mac(s.db.secret, "client/"+reg.Binding)
	var id, existing string
	err := s.db.QueryRow("SELECT id,binding FROM users JOIN sendkeys ON user=id WHERE hash=?", hash).Scan(&id, &existing)
	if err == nil {
		if binding != existing {
			reply(w, 409, nil)
			return
		}
		reply(w, 200, p.Session{Token: mac(s.db.secret, "session/"+id+binding)})
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, err)
		return
	}
	body := "网络连接正常。连续 95 秒收不到连接信号时会提醒你，恢复后也会通知。\n开启时间 " + p.Date(s.now())
	if err = s.push(reg.Key, reg.Name+"监控已开启", body); err != nil {
		log.Printf("注册推送失败: %v", err)
		reply(w, 502, nil)
		return
	}
	now := s.now()
	id = mac(s.db.secret, "id/"+rand.Text())
	token = mac(s.db.secret, "session/"+id+binding)
	encrypted := s.db.cipher.Seal(nil, nil, []byte(reg.Key), []byte(id))
	err = s.db.transaction(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO users(id,binding,auth,encrypted,name,created,last,since) VALUES(?,?,?,?,?,?,?,?)",
			id, binding, mac(s.db.secret, "auth/"+token), encrypted, reg.Name, now, now, now)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO sendkeys(hash,user) VALUES(?,?)", hash, id)
		return err
	})
	if err != nil {
		fail(w, err)
		return
	}
	log.Print("注册通知已受理")
	reply(w, 200, p.Session{Token: token})
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		reply(w, 405, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if r.URL.Path == "/v1/register" {
		s.bind(w, r, "")
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !hex64.MatchString(token) {
		reply(w, 401, nil)
		return
	}
	var pause p.Pause
	switch r.URL.Path {
	case "/v1/rekey":
		s.bind(w, r, token)
		return
	case "/v1/pause":
		if json.NewDecoder(r.Body).Decode(&pause) != nil || pause.Seconds < 1 || pause.Seconds > 30*86400 {
			reply(w, 400, nil)
			return
		}
	case "/v1/resume", "/v1/beat", "/v1/status":
	default:
		reply(w, 404, nil)
		return
	}
	var data any
	err := s.db.authorized(token, func(tx *sql.Tx, u *user) error {
		now := s.now()
		switch r.URL.Path {
		case "/v1/beat":
			return u.beat(tx, now, s.boot)
		case "/v1/status":
			report, err := u.report(tx, now)
			data = report
			return err
		default:
			return u.pause(tx, now, pause.Seconds)
		}
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		reply(w, 401, nil)
	case errors.Is(err, errOffline):
		reply(w, 409, nil)
	case err != nil:
		fail(w, err)
	case data == nil:
		reply(w, 204, nil)
	default:
		reply(w, 200, data)
	}
}
func main() {
	dir := flag.String("state", "/var/lib/netpulse-server", "data directory")
	flag.Parse()
	if flag.NArg() > 0 {
		if err := query(*dir, flag.Arg(0)); err != nil {
			log.Fatal(err)
		}
		return
	}
	db, err := openStore(*dir)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	s := newServer(db)
	h := http.Server{Addr: "127.0.0.1:18369", Handler: s, ReadTimeout: 5 * time.Second, WriteTimeout: 18 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 4096}
	listener, err := net.Listen("tcp", h.Addr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for range time.Tick(5 * time.Second) {
			if err := s.sweep(epoch()); err != nil {
				log.Print(err)
			}
		}
	}()
	go func() {
		for {
			found, err := s.deliver(epoch())
			if err != nil {
				log.Print(err)
			}
			if err != nil || !found {
				time.Sleep(time.Second)
			}
		}
	}()
	log.Printf("NetPulse 监听 %s", h.Addr)
	log.Fatal(h.Serve(listener))
}
