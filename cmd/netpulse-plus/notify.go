package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"time"
)

var maxKey = regexp.MustCompile("^scx-([1-9][0-9]{0,17})-[A-Za-z0-9]{24}$")

const purpose = "NetPulse-Plus/Max/v1"

func vault(dir string) (cipher.AEAD, error) {
	binding, err := privateFile(filepath.Join(dir, "binding"), 32)
	if err != nil || len(binding) != 32 {
		return nil, errors.New("请检查客户端绑定文件及权限")
	}
	mac := hmac.New(sha256.New, binding)
	mac.Write([]byte(purpose))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func saveKey(dir string, in io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(in, 256))
	if err != nil || len(b) == 256 || !maxKey.Match(bytes.TrimSpace(b)) {
		return errors.New("请从标准输入提供 Server酱 Max 的 SendKey")
	}
	g, err := vault(dir)
	if err != nil {
		return err
	}
	enc := g.Seal(nil, nil, bytes.TrimSpace(b), []byte(purpose))
	f, err := os.CreateTemp(dir, ".plus-*.cred")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(enc)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.New("保存推送配置失败")
	}
	return os.Rename(f.Name(), filepath.Join(dir, "plus.cred"))
}

func readKey(dir string) (string, error) {
	g, err := vault(dir)
	if err != nil {
		return "", err
	}
	enc, err := privateFile(filepath.Join(dir, "plus.cred"), 512)
	if err != nil {
		return "", errors.New("请执行 set-key 并检查推送文件权限")
	}
	key, err := g.Open(nil, nil, enc, []byte(purpose))
	if err != nil || !maxKey.Match(key) {
		return "", errors.New("无法解密推送配置，请重新执行 set-key")
	}
	return string(key), nil
}

var pushClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768},
}

// Only retry failures known to precede the HTTP request, or an explicit
// rate limit. A lost acknowledgement must not produce a second push.
func postMax(ctx context.Context, key string, a analysis) string {
	m := maxKey.FindStringSubmatch(key)
	if m == nil {
		return "failed"
	}
	title, body := a.message()
	b, _ := json.Marshal(map[string]string{"title": title, "desp": body})
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+m[1]+".max.ft07.com/v1/send", bytes.NewReader(b))
	if err != nil {
		return "failed"
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := pushClient.Do(req)
	if err != nil {
		if !connected.Load() {
			return "pending"
		}
		return "unknown"
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return "pending"
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != 408 {
		return "failed"
	}
	if res.StatusCode != 200 {
		return "unknown"
	}
	var receipt struct {
		ID string `json:"message_id"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&receipt) != nil || receipt.ID == "" {
		return "unknown"
	}
	return "sent"
}

type sender func(context.Context, string, analysis) string

func deliver(ctx context.Context, db *sql.DB, r reading, key string, send sender) error {
	if key == "" || r.CloudState != "在线" || r.PauseUntil > r.At || r.Probes["外网 HTTPS"].State != up || r.Probes["云端查询"].State != up {
		return nil
	}
	var raw []byte
	var start, tries int64
	err := db.QueryRow(`SELECT start,data,attempts FROM reports WHERE delivery='pending' AND due<=? AND settled>=? ORDER BY start LIMIT 1`, r.At, r.At-86400).Scan(&start, &raw, &tries)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var a analysis
	if err = json.Unmarshal(raw, &a); err != nil {
		return err
	}
	q, err := db.Exec(`UPDATE reports SET delivery='sending',due=?,attempts=attempts+1
  WHERE start=? AND delivery='pending' AND attempts=? AND due<=?`, r.At, start, tries, r.At)
	if err != nil {
		return err
	}
	if n, e := q.RowsAffected(); e != nil || n != 1 {
		return e
	}
	result := send(ctx, key, a)
	due := int64(0)
	if result == "pending" {
		backoff := []int64{60, 180, 600, 1800, 3600, 7200}
		if tries < 0 || tries >= int64(len(backoff)) {
			result = "failed"
		} else {
			due = r.At + backoff[tries]
		}
	}
	_, err = db.Exec("UPDATE reports SET delivery=?,due=? WHERE start=? AND delivery='sending'", result, due, start)
	return err
}
