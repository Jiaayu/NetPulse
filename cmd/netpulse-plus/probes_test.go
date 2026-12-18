package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func TestProbeBoundaries(t *testing.T) {
	old := client.Transport
	defer func() { client.Transport = old }()
	client.Transport = transport(func(req *http.Request) (*http.Response, error) {
		auth := req.Header.Get("Authorization")
		if req.URL.Host == "status.invalid" {
			if req.Method != "POST" || req.URL.Path != "/netpulse/v1/status" || auth != "Bearer test" {
				t.Error("unexpected status request")
			}
			return response(200, fmt.Sprintf(`{"Now":%d,"State":"在线"}`, time.Now().Unix())), nil
		}
		if auth != "" {
			t.Error("credential on unrelated probe")
		}
		switch req.URL.Host {
		case "primary.invalid":
			return response(503, ""), nil
		case "secondary.invalid":
			return response(204, ""), nil
		case "router.invalid":
			return response(401, ""), nil
		}
		return nil, errors.New("unexpected request")
	})
	ctx := context.Background()
	r, err := status(ctx, session{"https://status.invalid/netpulse", "test"})
	if err != nil || r.State != "在线" {
		t.Fatal("missing cloud state")
	}
	if checkWeb(ctx, []string{"https://primary.invalid", "https://secondary.invalid"}) != up {
		t.Fatal("no fallback")
	}
	if httpProbe(ctx, "http://router.invalid/", true) != up {
		t.Fatal("protected page is reachable")
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse || pushClient.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect allowed")
	}
	for _, url := range []string{"http://example.org", "https://user@example.org", "https://example.org/?secret", "https://example.org/#frag"} {
		if validHTTPS(url) {
			t.Fatal("untrusted target accepted")
		}
	}
}

func TestPublicVersion(t *testing.T) {
	for _, tc := range []struct{ input, expected string }{
		{`{"code":0,"hardware":"TEST","romversion":"1.2.3"}`, "1.2.3"},
		{`{"code":0,"hardware":"OTHER","romversion":"1.2.3"}`, ""},
		{`{"code":1,"hardware":"TEST","romversion":"1.2.3"}`, ""},
		{`{"code":0,"hardware":"TEST","romversion":"other content"}`, ""},
	} {
		if parseVersion(strings.NewReader(tc.input), "TEST") != tc.expected {
			t.Error("version validation")
		}
	}
}

func TestDeliveryReceipts(t *testing.T) {
	old := pushClient.Transport
	defer func() { pushClient.Transport = old }()
	k := "scx-" + "1-" + strings.Repeat("X", 24)
	for _, tc := range []struct {
		code         int
		body, expect string
	}{
		{200, `{"message_id":"accepted"}`, "sent"}, {200, "{}", "unknown"}, {401, "", "failed"},
		{429, "", "pending"}, {500, "", "unknown"}, {0, "", "unknown"}, {-1, "", "pending"},
	} {
		pushClient.Transport = transport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "1.max.ft07.com" || req.Header.Get("Authorization") != "Bearer "+k || strings.Contains(req.URL.String(), k) {
				t.Error("invalid target")
			}
			if tc.code <= 0 {
				if tc.code == 0 {
					httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
				}
				return nil, errors.New("network unavailable")
			}
			return response(tc.code, tc.body), nil
		})
		if got := postMax(context.Background(), k, analysis{}); got != tc.expect {
			t.Errorf("%d: got %s", tc.code, got)
		}
	}
}

func TestPrivateState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	dir := t.TempDir()
	write := func(name, stringData string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(stringData), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("binding", strings.Repeat("b", 32))
	k := "scx-" + "1-" + strings.Repeat("X", 24)
	if err := saveKey(dir, strings.NewReader(k)); err != nil {
		t.Fatal(err)
	}
	if got, err := readKey(dir); err != nil || got != k {
		t.Fatal("sealed key failed round trip")
	}
	enc, err := os.ReadFile(filepath.Join(dir, "plus.cred"))
	if err != nil || bytes.Contains(enc, []byte(k)) {
		t.Fatal("missing or unsealed key")
	}
	write("binding", strings.Repeat("c", 32))
	if _, err = readKey(dir); err == nil {
		t.Fatal("wrong binding allowed")
	}
	cfg := `{"Gateway":"10.0.0.1","Mesh":["10.0.0.2"],"DNS":["example.org"],"HTTPS":["https://example.org"],"Direct":"192.0.2.1:443"}`
	path := filepath.Join(dir, "plus.json")
	write("plus.json", cfg)
	if _, err = readConfig(path); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{cfg + "{}", strings.Replace(cfg, "10.0.0.2", "-f", 1), strings.Replace(cfg, "10.0.0.2", "10.0.0.1", 1), strings.Replace(cfg, "DNS", "Invalid", 1)} {
		write("plus.json", s)
		if _, err = readConfig(path); err == nil {
			t.Fatal("accepted invalid config")
		}
	}
	write("client.json", `{"Server":"https://status.invalid","Token":"`+strings.Repeat("a", 64)+`"}`)
	if _, err = readSession(dir); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(dir, "client.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = readSession(dir); err == nil {
		t.Fatal("public credentials accepted")
	}
	db, err := openStore(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	put(t, db, sample(100, "DNS"), p.Report{})
	db.Close()
	db, err = openStore(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	put(t, db, sample(130, "DNS"), p.Report{})
	put(t, db, sample(160), p.Report{})
	put(t, db, sample(190), p.Report{})
	if scalar(t, db, "SELECT count(*) FROM reports") != "1" {
		t.Fatal("incident lost across reopen")
	}
}
