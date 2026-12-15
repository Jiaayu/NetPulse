package main

import (
	"bytes"

	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

type fixture struct {
	t *testing.T
	*server
	dir  string
	at   int64
	sent []string
}

func setupTest(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir(), t: t, at: time.Date(2026, 1, 1, 12, 0, 0, 0, p.Zone).Unix()}
	f.start()
	t.Cleanup(func() { f.db.Close() })
	return f
}
func (f *fixture) start() {
	db, err := openStore(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	f.server = newServer(db)
	f.boot = f.at
	f.now = func() int64 { return f.at }
	f.push = func(k, t, b string) error { f.sent = append(f.sent, k+" "+t+" "+b); return nil }
	f.connected = func() bool { return true }
}
func (f *fixture) request(path, token string, body any, want int) []byte {
	f.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/v1/"+path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Errorf("%s got %d, want %d", path, w.Code, want)
	}
	return w.Body.Bytes()
}
func reg(i int) p.Registration {
	return p.Registration{Key: fmt.Sprintf("sctp%dtfixture00000000", i), Name: "家中网络", Binding: fmt.Sprintf("%064x", i)}
}
func (f *fixture) register(i int) string {
	f.t.Helper()
	var session p.Session
	if err := json.Unmarshal(f.request("register", "", reg(i), 200), &session); err != nil || len(session.Token) != 64 {
		f.t.Fatal("registration failed")
	}
	return session.Token
}
func (f *fixture) status(token string) p.Report {
	f.t.Helper()
	var r p.Report
	if err := json.Unmarshal(f.request("status", token, nil, 200), &r); err != nil {
		f.t.Fatal(err)
	}
	return r
}
func (f *fixture) advance(seconds int64) {
	f.t.Helper()
	f.at += seconds
	if err := f.sweep(f.at); err != nil {
		f.t.Fatal(err)
	}
	f.flush()
}
func (f *fixture) flush() {
	f.t.Helper()
	for {
		ok, err := f.deliver(f.at)
		if err != nil {
			f.t.Fatal(err)
		}
		if !ok {
			return
		}
	}
}
func TestRegistrationIsolation(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	b := f.register(2)
	if a == b || f.register(1) != a || len(f.sent) != 2 {
		t.Fatal("registration must be idempotent")
	}
	other := reg(1)
	other.Binding = reg(3).Binding
	f.request("register", "", other, 409)
	f.request("status", strings.Repeat("0", 64), nil, 401)
	f.request("beat", "", nil, 401)
	f.advance(60)
	f.request("beat", b, nil, 204)
	f.advance(34)
	if len(f.sent) != 2 || f.status(a).State != "在线" {
		t.Fatal("too early")
	}
	f.advance(1)
	f.advance(10)
	if len(f.sent) != 3 || !strings.HasPrefix(f.sent[2], reg(1).Key) || !strings.Contains(f.sent[2], "断网时间") || strings.Contains(f.sent[2], "心跳") {
		t.Fatal("wrong alert")
	}
	if f.status(a).State != "离线" || f.status(b).State != "在线" || len(f.status(b).Recent) != 0 {
		t.Fatal("isolation")
	}
	f.request("pause", a, p.Pause{Seconds: 60}, 409)
	f.request("beat", a, nil, 204)
	f.request("beat", a, nil, 204)
	f.flush()
	r := f.status(a)
	if len(f.sent) != 4 || !strings.Contains(f.sent[3], "已恢复") || !strings.HasPrefix(f.sent[3], reg(1).Key) || r.DownTime != 90 || r.Today != 1 || r.Month != 1 || r.Recent[0].End != f.at {
		t.Fatal("wrong recovery", r)
	}
}
func TestRejectedKeyAndRateLimit(t *testing.T) {
	f := setupTest(t)
	bad := reg(1)
	bad.Key = "invalid"
	f.request("register", "", bad, 400)
	// Even a malformed registration consumes one of the five attempts.
	f.at += 60
	f.push = func(string, string, string) error { return errors.New("invalid") }
	for i := 0; i < 5; i++ {
		f.request("register", "", reg(1), 502)
	}
	f.request("register", "", reg(1), 429)
	var n int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil || n != 0 {
		t.Fatal("invalid key stored")
	}
}
func TestMaintenance(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.request("pause", a, p.Pause{}, 400)
	f.request("pause", a, p.Pause{Seconds: 3600}, 204)
	f.advance(300)
	if f.status(a).State != "维护中" {
		t.Fatal("pause failed")
	}
	f.request("resume", a, nil, 204)
	f.advance(94)
	f.request("beat", a, nil, 204)
	f.request("pause", a, p.Pause{Seconds: 1800}, 204)
	f.advance(1894)
	if len(f.sent) != 1 {
		t.Fatal("early alert")
	}
	f.advance(1)
	if f.status(a).State != "离线" {
		t.Fatal("maintenance never expired")
	}
}
func TestRestartAndEncryption(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.db.Close()
	raw, err := os.ReadFile(filepath.Join(f.dir, "monitor.db"))
	if err != nil || bytes.Contains(raw, []byte(reg(1).Key)) || bytes.Contains(raw, []byte(a)) {
		t.Fatal("plaintext on disk")
	}
	f.at += 100
	f.start()
	f.advance(119)
	if len(f.sent) != 1 {
		t.Fatal("startup grace")
	}
	f.advance(1)
	f.db.Close()
	f.start()
	f.advance(130)
	if len(f.sent) != 2 || f.status(a).State != "离线" {
		t.Fatal("duplicate alert")
	}
	f.request("beat", a, nil, 204)
	f.db.Close()
	f.start()
	f.flush()
	if len(f.sent) != 3 || f.status(a).Pending != 0 {
		t.Fatal("lost notification")
	}
}
func TestLateHeartbeatAndRetry(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	b := f.register(2)
	f.at += 96
	f.request("beat", a, nil, 204)
	f.request("beat", b, nil, 204)
	good := f.push
	f.push = func(k, title, body string) error {
		if k == reg(1).Key {
			return errors.New("upstream unavailable")
		}
		return good(k, title, body)
	}
	f.flush()
	if f.status(a).Pending != 2 || f.status(b).Pending != 0 {
		t.Fatal("queue order")
	}
	f.push = good
	f.advance(10)
	if len(f.sent) != 6 || !strings.Contains(f.sent[4], "可能已断网") || !strings.Contains(f.sent[5], "已恢复") {
		t.Fatal("delivery order")
	}
}
func TestFlapping(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	for i := 0; i < 4; i++ {
		f.advance(96)
		f.request("beat", a, nil, 204)
		f.flush()
	}
	if len(f.sent) != 6 || !strings.Contains(f.sent[5], "反复断网") {
		t.Fatal("flapping")
	}
	for i := 0; i < 4; i++ {
		f.advance(30)
		f.request("beat", a, nil, 204)
	}
	f.flush()
	if len(f.sent) != 7 || !strings.Contains(f.sent[6], "已稳定") || f.status(a).Today != 4 {
		t.Fatal("stable")
	}
}
func TestBatchOutage(t *testing.T) {
	f := setupTest(t)
	for i := 1; i <= 3; i++ {
		f.register(i)
	}
	f.connected = func() bool { return false }
	f.at += 100
	if f.sweep(f.at) == nil || len(f.sent) != 3 {
		t.Fatal("missing server fault protection")
	}
	f.connected = func() bool { return true }
	f.advance(1)
	if len(f.sent) != 6 {
		t.Fatal("missed batch")
	}
}
func TestConcurrentBeats(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.advance(100)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); f.request("beat", a, nil, 204) }()
	}
	wg.Wait()
	f.flush()
	if len(f.sent) != 3 {
		t.Fatal("duplicate recovery")
	}
}
func TestMonthBoundary(t *testing.T) {
	f := setupTest(t)
	f.at = time.Date(2026, 1, 31, 23, 58, 0, 0, p.Zone).Unix()
	a := f.register(1)
	f.advance(130)
	f.request("beat", a, nil, 204)
	r := f.status(a)
	if r.DownTime != 10 || r.Month != 0 || r.Observed != 10 || r.Today != 0 {
		t.Fatal(r)
	}
	if err := query(f.dir, "status"); err != nil {
		t.Fatal(err)
	}
}
