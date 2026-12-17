package main

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

func countRows(t *testing.T, s *store, stmt string) int {
	t.Helper()
	var n int
	if err := s.QueryRow(stmt).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestBriefSameSecond(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.at += 97
	f.request("beat", a, nil, 204)
	f.flush()
	if len(f.sent) != 2 || !strings.Contains(f.sent[1], "🟡 家中网络 · 短暂中断，已恢复 · 约 1分22秒") || f.status(a).Today != 1 {
		t.Fatal(f.sent)
	}
	if countRows(t, f.db, "SELECT count(distinct event) FROM deliveries") != 3 {
		t.Fatal("missing audit entries")
	}
}
func TestQueuedOfflineReplaced(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	good := f.push
	f.push = func(string, string, string) error { return errors.New("busy") }
	f.advance(100)
	if f.status(a).Pending != 1 {
		t.Fatal("missing retry")
	}
	f.push = good
	f.at += 2
	f.request("beat", a, nil, 204)
	f.flush()
	f.advance(10)
	if len(f.sent) != 2 || !strings.Contains(f.sent[1], "短暂中断") {
		t.Fatal(f.sent)
	}
}
func TestBadCredentialNeverBlocksOthers(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	b := f.register(2)
	if _, err := f.db.Exec("UPDATE users SET encrypted=x'00' WHERE auth=?", mac(f.db.secret, "auth/"+a)); err != nil {
		t.Fatal(err)
	}
	f.advance(95)
	if f.status(a).Failed != 1 || f.status(b).Pending != 0 || len(f.sent) != 3 || !strings.HasPrefix(f.sent[2], reg(2).Key) {
		t.Fatal(f.sent)
	}
}
func TestReminderIntervals(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	if !f.status(a).Reminders {
		t.Fatal("reminders must default on")
	}
	f.advance(95)
	f.advance(1719)
	if len(f.sent) != 2 {
		t.Fatal("early reminder")
	}
	for _, gap := range []int64{1, 5400, 43200, 43200} {
		f.advance(gap)
	}
	if len(f.sent) != 6 || !strings.Contains(f.sent[2], "30 分钟") || !strings.Contains(f.sent[3], "2 小时") {
		t.Fatal(f.sent)
	}
	f.request("beat", a, nil, 204)
	f.flush()
	if len(f.sent) != 7 || !strings.Contains(f.sent[6], "🟢") {
		t.Fatal("recovery")
	}
}
func TestReminderPreference(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.request("reminders", a, map[string]bool{"Enabled": false}, 204)
	f.db.Close()
	f.start()
	f.advance(100)
	f.advance(7200)
	if len(f.sent) != 2 || f.status(a).Reminders {
		t.Fatal("setting lost")
	}
	f.request("reminders", a, map[string]bool{"Enabled": true}, 204)
	f.advance(43200)
	if len(f.sent) != 3 {
		t.Fatal("no reminder")
	}
}
func TestSharedFaultAndOverlappingMaintenance(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	b := f.register(2)
	f.probe = func() string { return "" }
	if err := f.guard(f.at, false); err != nil {
		t.Fatal(err)
	}
	f.request("pause", a, p.Pause{Seconds: 60}, 204)
	f.advance(30)
	f.probe = func() string { return "proxy" }
	f.at += 70
	if f.sweep(f.at) == nil {
		t.Fatal("need confirmation")
	}
	f.advance(5)
	f.advance(60)
	if f.status(a).State != "监控中断" || f.status(b).Today != 0 {
		t.Fatal("shared fault reported as client outage")
	}
	f.probe = func() string { return "" }
	f.advance(5)
	f.request("beat", a, nil, 204)
	f.request("beat", b, nil, 204)
	f.advance(30)
	if r := f.status(a); r.Observed != 30 || r.DownTime != 0 || r.Excluded != 170 {
		t.Fatal(r)
	}
	if r := f.status(b); r.Observed != 60 || r.Today != 0 || r.Excluded != 140 {
		t.Fatal(r)
	}
	if len(f.sent) != 2 {
		t.Fatal("false client notifications")
	}
}
func TestTwoUserSharedCheck(t *testing.T) {
	f := setupTest(t)
	f.register(1)
	f.register(2)
	f.connected = func() bool { return false }
	if err := f.sweep(f.at + 99); err == nil {
		t.Fatal("did not check with two clients")
	}
}
func TestObserver(t *testing.T) {
	var o observer
	calls := 0
	fn := func(string, string) error { calls++; return nil }
	for i := 0; i < 5; i++ {
		o.step(false, false, fn)
	}
	if calls != 0 {
		t.Fatal("home outage")
	}
	for i := 0; i < 7; i++ {
		o.step(false, true, fn)
	}
	if calls != 1 {
		t.Fatal("missing alert or duplicate")
	}
	o.step(true, true, fn)
	o.step(true, true, fn)
	if calls != 2 || o.alerted {
		t.Fatal("no recovery")
	}
}
func TestHealthRequest(t *testing.T) {
	f := setupTest(t)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/v1/health", nil))
	if w.Code != 204 || w.Header().Get("X-NetPulse") != "ok" || w.Body.Len() != 0 {
		t.Fatal("health")
	}
}
func TestAdminAndRebinding(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.advance(100)
	f.request("beat", a, nil, 204)
	f.flush()
	var id string
	if err := f.db.QueryRow("SELECT substr(id,1,8) FROM users").Scan(&id); err != nil {
		t.Fatal(err)
	}
	act := func(cmd string) {
		t.Helper()
		if err := f.db.manage([]string{cmd, id}, f.at); err != nil {
			t.Fatal(err)
		}
	}
	act("disable")
	f.request("beat", a, nil, 401)
	f.advance(420)
	act("enable")
	f.request("beat", a, nil, 204)
	if f.status(a).Excluded != 420 {
		t.Fatal("exclusions")
	}
	act("unbind")
	f.request("beat", a, nil, 401)
	r := reg(1)
	r.Binding = reg(2).Binding
	f.request("register", "", r, 200)
	f.request("beat", a, nil, 401)
	if countRows(t, f.db, "SELECT COUNT(*) FROM incidents") != 1 {
		t.Fatal("lost history")
	}
	for _, q := range [][]string{{"status"}, {"users"}, {"stats", "--month"}, {"history", "--today"}, {"notifications", "--today", "--id=" + id}} {
		if err := query(f.dir, q[0], q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	if f.db.manage([]string{"delete", id}, f.at) == nil {
		t.Fatal("unconfirmed deletion")
	}
	if err := f.db.manage([]string{"delete", id, "--confirm"}, f.at); err != nil {
		t.Fatal(err)
	}
	if countRows(t, f.db, "SELECT count(*) FROM users") != 0 {
		t.Fatal("not deleted")
	}
}
func TestBackupRecoverAndRetention(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	root := t.TempDir()
	k := filepath.Join(root, "key")
	if err := os.WriteFile(k, bytes.Repeat([]byte("k"), 32), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NETPULSE_BACKUP_KEY", k)
	t.Setenv("NETPULSE_BACKUP_DIR", root)
	if err := backupCommand(f.dir, []string{"backup"}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(root, "day-*.npb"))
	if len(files) != 1 {
		t.Fatal("backup missing")
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || bytes.Contains(raw, f.db.secret) || bytes.Contains(raw, []byte("SQLite format")) {
		t.Fatal("incorrect encryption")
	}
	target := filepath.Join(root, "restore")
	if err = backupCommand(target, []string{"restore", files[0]}); err != nil {
		t.Fatal(err)
	}
	restored, err := openStore(target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err = restored.authorized(a, func(tx *sql.Tx, u *user) error { return nil }); err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if err = os.WriteFile(files[0], raw, 0600); err != nil {
		t.Fatal(err)
	}
	if backupCommand(f.dir, []string{"verify", files[0]}) == nil {
		t.Fatal("accepted damaged backup")
	}
	for i := 0; i < 12; i++ {
		f := filepath.Join(root, "day-"+time.Now().AddDate(0, 0, -i).Format("2006-01-02")+".npb")
		if err = os.WriteFile(f, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = keep(root, "day-????-??-??.npb", 7); err != nil {
		t.Fatal(err)
	}
	files, _ = filepath.Glob(filepath.Join(root, "day-*.npb"))
	if len(files) != 7 {
		t.Fatal("retention")
	}
}

func TestPerUserConcurrency(t *testing.T) {
	f := setupTest(t)
	f.register(1)
	f.register(2)
	f.at += 96
	if err := f.sweep(f.at); err != nil {
		t.Fatal(err)
	}
	entered, finish := make(chan struct{}), make(chan struct{})
	f.push = func(key, title, body string) error {
		if key == reg(1).Key {
			close(entered)
			<-finish
		}
		return nil
	}
	// Pick the first queued account rather than relying on DB row order.
	if _, err := f.db.Exec("UPDATE outbox SET due=? WHERE user=(SELECT user FROM sendkeys WHERE hash=?)", f.at+1, mac(f.db.secret, "key/"+reg(2).Key)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := f.deliver(f.at); done <- err }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker blocked")
	}
	ok, err := f.deliver(f.at + 1)
	close(finish)
	if e := <-done; e != nil || err != nil || !ok {
		t.Fatal("worker isolation", e, err)
	}
	if countRows(t, f.db, "SELECT count(*) FROM outbox") != 0 {
		t.Fatal("queue not drained")
	}
}
func TestTemporaryPermanentAndRetention(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	calls := 0
	f.push = func(k, t, b string) error {
		calls++
		if calls == 1 {
			return errors.New("retry")
		}
		return permanent("key disabled")
	}
	f.advance(95)
	f.advance(9)
	if calls != 1 || f.status(a).Pending != 1 {
		t.Fatal("backoff")
	}
	f.advance(1)
	if calls != 2 || f.status(a).Pending != 0 || f.status(a).Failed != 1 {
		t.Fatal("permanent error")
	}
	if err := f.healthTransition(f.at+91*86400, ""); err != nil {
		t.Fatal(err)
	}
	if countRows(t, f.db, "SELECT count(*) FROM deliveries") != 0 || countRows(t, f.db, "SELECT count(*) FROM incidents") != 1 {
		t.Fatal("retention")
	}
}
func TestServiceRestartGapAndAdministrator(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	b := f.register(2)
	if err := f.db.QueryRow("SELECT substr(id,1,8) FROM users WHERE auth=?", mac(f.db.secret, "auth/"+a)).Scan(&f.admin); err != nil {
		t.Fatal(err)
	}
	if err := f.healthTransition(f.at, ""); err != nil {
		t.Fatal(err)
	}
	f.at += 240
	if err := f.healthTransition(f.at, ""); err != nil {
		t.Fatal(err)
	}
	f.request("beat", b, nil, 204)
	if r := f.status(b); r.Excluded != 240 || r.Today != 0 {
		t.Fatal(r)
	}
	f.at += 30
	if err := f.healthTransition(f.at, "TLS"); err != nil {
		t.Fatal(err)
	}
	f.flush()
	if len(f.sent) != 3 || !strings.HasPrefix(f.sent[2], reg(1).Key) {
		t.Fatal("wrong admin")
	}
	f.at += 30
	if err := f.healthTransition(f.at, ""); err != nil {
		t.Fatal(err)
	}
	f.flush()
	if len(f.sent) != 4 || !strings.Contains(f.sent[3], "监控服务已恢复") {
		t.Fatal(f.sent)
	}
}
func TestMaxMessageID(t *testing.T) {
	old := upstream
	defer func() { upstream = old }()
	upstream = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"message_id":"1234"}`))}, nil
	})}
	f := setupTest(t)
	f.push = nil
	req := reg(1)
	req.Key = sampleKey()
	f.request("register", "", req, 200)
	f.advance(96)
	if countRows(t, f.db, "SELECT count(*) FROM deliveries WHERE provider='1234' AND outcome='已受理'") != 2 {
		t.Fatal("missing Max IDs")
	}
}
