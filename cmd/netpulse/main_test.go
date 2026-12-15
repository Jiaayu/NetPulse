package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

func TestSetupAndReadOnlyQuery(t *testing.T) {
	dir := t.TempDir()
	key := "fake-sendkey"
	token := strings.Repeat("1", 64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RawQuery != "" {
			t.Error("request format")
		}
		switch r.URL.Path {
		case "/netpulse/v1/register":
			var b p.Registration
			if json.NewDecoder(r.Body).Decode(&b) != nil || b.Key != key || len(b.Binding) != 64 || b.PushURL != "https://27.max.ft07.com" {
				t.Error("registration")
			}
			json.NewEncoder(w).Encode(p.Session{Token: token})
		case "/netpulse/v1/status":
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("unauthorized")
			}
			json.NewEncoder(w).Encode(p.Report{Name: "家中网络", State: "在线"})
		default:
			t.Error("unexpected action")
		}
	}))
	defer server.Close()
	old := httpClient
	defer func() { httpClient = old }()
	httpClient = server.Client()
	if err := setup(dir, server.URL+"/netpulse/", "家中网络", "https://27.max.ft07.com", strings.NewReader(key+"\r\n")); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "client.json"))
	if err != nil || bytes.Contains(cfg, []byte(key)) {
		t.Fatal("stored SendKey")
	}
	for _, a := range []string{"status", "history"} {
		if err := run(dir, []string{a}); err != nil {
			t.Fatal(err)
		}
	}
}
func TestURL(t *testing.T) {
	if !validURL("https://192.0.2.1/netpulse") {
		t.Fatal("IP rejected")
	}
	for _, s := range []string{"http://192.0.2.1", "https://user@example.org", "https://example.org/?key=x", "https:///malformed"} {
		if validURL(s) {
			t.Error("invalid endpoint allowed")
		}
	}
}
