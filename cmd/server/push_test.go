package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func send(key, title, body string) error { _, err := sendWithID(key, title, body); return err }

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sampleKey() string { return "scx-27-" + strings.Repeat("Az7", 8) }

func TestMaxProtocol(t *testing.T) {
	old := upstream
	defer func() { upstream = old }()
	key := sampleKey()
	response := `{"message_id":"38","pushid":"38"}`
	upstream = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://27.max.ft07.com/v1/send" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("wrong Max protocol")
		}
		var data map[string]string
		if json.NewDecoder(r.Body).Decode(&data) != nil || data["title"] != "测试" || data["desp"] != "内容" || len(data) != 3 || data["short"] != "内容" {
			t.Fatal("wrong body")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}
	if err := send(key, "测试", "内容"); err != nil {
		t.Fatal(err)
	}
	response = `{"code":0}`
	if send(key, "测试", "内容") == nil {
		t.Fatal("missing Max message id")
	}
	if send("scx-27-short", "测试", "内容") == nil {
		t.Fatal("invalid Max key accepted")
	}
}

func TestLegacyProtocol(t *testing.T) {
	old := upstream
	defer func() { upstream = old }()
	key := reg(12).Key
	upstream = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "12.push.ft07.com" || r.URL.Path != "/send/"+key+".send" || r.Method != "POST" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected legacy format")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})}
	if err := send(key, "测试", "消息"); err != nil {
		t.Fatal(err)
	}
	upstream.Transport = transportFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if err := send(key, "测试", "消息"); err == nil || strings.Contains(err.Error(), key) {
		t.Fatal("error leaked key")
	}
}

func TestMaxKeyRotation(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	f.advance(100)
	f.request("beat", a, nil, 204)
	f.flush()
	b := f.register(2)
	body := map[string]string{"Key": sampleKey(), "PushURL": "https://27.max.ft07.com"}
	f.request("rekey", strings.Repeat("0", 64), body, 401)
	good := f.push
	f.push = func(string, string, string) error { return errors.New("not accepted") }
	f.request("rekey", a, body, 502)
	f.push = good
	if f.register(1) != a {
		t.Fatal("failed update changed binding")
	}
	f.at += 60
	f.request("rekey", a, body, 204)
	f.request("rekey", a, body, 204)
	f.request("rekey", b, body, 409)
	f.db.Close()
	f.start()
	r := reg(1)
	r.Key = sampleKey()
	raw := f.request("register", "", r, 200)
	if !strings.Contains(string(raw), a) || f.status(a).Today != 1 || f.status(b).Today != 0 {
		t.Fatal("binding or history lost")
	}
	f.request("beat", a, nil, 204)
	f.advance(60)
	f.request("beat", b, nil, 204)
	f.advance(35)
	if !strings.HasPrefix(f.sent[len(f.sent)-1], sampleKey()) {
		t.Fatal("wrong recipient")
	}
}

func TestMaxRegistration(t *testing.T) {
	f := setupTest(t)
	r := reg(1)
	r.Key = sampleKey()
	r.PushURL = "https://27.max.ft07.com/"
	f.request("register", "", r, 200)
	r.Binding = reg(2).Binding
	f.request("register", "", r, 409)
	if len(f.sent) != 1 || !strings.HasPrefix(f.sent[0], sampleKey()) {
		t.Fatal("invalid Max registration")
	}
}

func TestMismatchedAddresses(t *testing.T) {
	f := setupTest(t)
	r := reg(1)
	r.Key = sampleKey()
	for _, address := range []string{"https://28.max.ft07.com", "https://27.max.ft07.com.example.org", "http://27.max.ft07.com", "https://27.max.ft07.com@other.example.org"} {
		r.PushURL = address
		f.request("register", "", r, 422)
	}
	if len(f.sent) != 0 {
		t.Fatal("sent with mismatched address")
	}
	r.PushURL = "https://27.max.ft07.com/v1/send"
	f.request("register", "", r, 200)
}

func TestIndependentMaxAccounts(t *testing.T) {
	f := setupTest(t)
	var tokens []string
	for i, uid := range []string{"27", "28"} {
		r := reg(i + 1)
		r.Key = strings.Replace(sampleKey(), "-27-", "-"+uid+"-", 1)
		r.PushURL = "https://" + uid + ".max.ft07.com"
		var session struct{ Token string }
		if err := json.Unmarshal(f.request("register", "", r, 200), &session); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, session.Token)
	}
	f.advance(60)
	f.request("beat", tokens[1], nil, 204)
	f.advance(35)
	if len(f.sent) != 3 || !strings.HasPrefix(f.sent[2], sampleKey()) || f.status(tokens[1]).Today != 0 {
		t.Fatal("recipient mismatch")
	}
}

func TestUpgradeFromLegacyDatabase(t *testing.T) {
	f := setupTest(t)
	a := f.register(1)
	hash := mac(f.db.secret, "key/"+reg(1).Key)
	encrypted := f.db.cipher.Seal(nil, nil, []byte(reg(1).Key), []byte(hash))
	if _, err := f.db.Exec("DROP TABLE sendkeys"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE users SET id=?,encrypted=?,auth=?", hash, encrypted, mac(f.db.secret, "auth/"+a)); err != nil {
		t.Fatal(err)
	}
	f.db.Close()
	f.start()
	if f.status(a).State != "在线" {
		t.Fatal("existing credential rejected")
	}
	f.advance(120)
	if len(f.sent) != 2 || !strings.HasPrefix(f.sent[1], reg(1).Key) {
		t.Fatal("lost legacy recipient")
	}
}
