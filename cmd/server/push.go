package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var maxKey = regexp.MustCompile("^scx-([1-9][0-9]{0,17})-[A-Za-z0-9]{24}$")
var legacyKey = regexp.MustCompile("^sctp([1-9][0-9]{0,17})t[a-zA-Z0-9]{8,128}$")
var upstream = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// A SendKey encodes its own destination. Never forward credentials to a
// caller-provided host. Clients predating PushURL can omit it.
func matchesAddress(key, address string) bool {
	if address == "" {
		return true
	}
	got := strings.TrimSuffix(strings.TrimSpace(address), "/")
	if parts := maxKey.FindStringSubmatch(key); parts != nil {
		base := "https://" + parts[1] + ".max.ft07.com"
		return got == base || got == base+"/v1/send"
	}
	parts := legacyKey.FindStringSubmatch(key)
	return parts != nil && got == "https://"+parts[1]+".push.ft07.com"
}

func reachable() bool {
	r, err := upstream.Head("https://max.ft07.com/")
	if err != nil {
		return false
	}
	r.Body.Close()
	return true
}

func send(key, title, body string) error {
	var r *http.Response
	var err error
	parts := maxKey.FindStringSubmatch(key)
	if parts != nil {
		data, e := json.Marshal(map[string]string{"title": title, "desp": body})
		if e != nil {
			return e
		}
		req, e := http.NewRequest("POST", "https://"+parts[1]+".max.ft07.com/v1/send", bytes.NewReader(data))
		if e != nil {
			return errors.New("无法创建推送请求")
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		r, err = upstream.Do(req)
	} else if legacy := legacyKey.FindStringSubmatch(key); legacy != nil {
		// Max's old-key takeover keeps the original SC3 endpoint intact.
		endpoint := "https://" + legacy[1] + ".push.ft07.com/send/" + key + ".send"
		r, err = upstream.PostForm(endpoint, url.Values{"title": {title}, "desp": {body}})
	} else {
		return errors.New("invalid SendKey format")
	}
	// Transport errors may include a legacy URL with credentials.
	if err != nil {
		return errors.New("推送接口连接异常，受理状态未知")
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("推送接口返回 HTTP %d", r.StatusCode)
	}
	var result struct {
		Code      *int
		MessageID string `json:"message_id"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&result) != nil {
		return errors.New("推送接口未确认受理")
	}
	if parts != nil {
		if result.MessageID == "" {
			return errors.New("Max 未返回消息编号")
		}
		return nil
	}
	if result.Code == nil {
		return errors.New("兼容接口未返回受理状态")
	}
	if *result.Code != 0 {
		return fmt.Errorf("推送未受理，返回码 %d", *result.Code)
	}
	return nil
}

var delays = []int64{10, 30, 60, 120, 300, 600, 1800, 3600}

// A single worker preserves ordering per recipient. Backoff for one account
// doesn't prevent delivery to another. Never hold a database lock over HTTPS.
func (s *server) deliver(now int64) (bool, error) {
	var id, title, body string
	var seq int64
	var tries int
	var encrypted []byte
	err := s.db.QueryRow(`SELECT o.seq,o.user,o.title,o.body,o.tries,u.encrypted
 FROM outbox o JOIN users u ON o.user=u.id
 WHERE o.due BETWEEN 0 AND ? AND NOT EXISTS (
 SELECT 1 FROM outbox b WHERE b.user=o.user AND b.seq<o.seq AND b.due>=0)
 ORDER BY o.seq LIMIT 1`, now).Scan(&seq, &id, &title, &body, &tries, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key, err := s.db.cipher.Open(nil, nil, encrypted, []byte(id))
	if err != nil {
		return false, errors.New("cannot decrypt SendKey")
	}
	if err = s.push(string(key), title, body); err != nil {
		due := int64(-1)
		if tries < len(delays) {
			due = now + delays[tries]
		}
		log.Printf("推送失败 seq=%d attempt=%d retry=%d: %v", seq, tries+1, due, err)
		_, err = s.db.Exec("UPDATE outbox SET tries=tries+1,due=? WHERE seq=?", due, seq)
		return true, err
	}
	log.Printf("推送已受理 seq=%d title=%s", seq, title)
	_, err = s.db.Exec("DELETE FROM outbox WHERE seq=?", seq)
	return true, err
}
