package main

import (
	"bytes"

	"encoding/json"
	"errors"
	"fmt"
	"io"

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

type permanentError struct{ error }

func permanent(msg string) error { return permanentError{errors.New(msg)} }

func sendWithID(key, title, body string) (string, error) {
	var r *http.Response
	var err error
	parts := maxKey.FindStringSubmatch(key)
	if parts != nil {
		data, e := json.Marshal(map[string]string{"title": title, "desp": strings.ReplaceAll(body, "\n", "  \n"), "short": preview(body)})
		if e != nil {
			return "", e
		}
		req, e := http.NewRequest("POST", "https://"+parts[1]+".max.ft07.com/v1/send", bytes.NewReader(data))
		if e != nil {
			return "", errors.New("无法创建推送请求")
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		r, err = upstream.Do(req)
	} else if legacy := legacyKey.FindStringSubmatch(key); legacy != nil {
		// Max's old-key takeover keeps the original SC3 endpoint intact.
		endpoint := "https://" + legacy[1] + ".push.ft07.com/send/" + key + ".send"
		r, err = upstream.PostForm(endpoint, url.Values{"title": {title}, "desp": {body}})
	} else {
		return "", permanent("invalid SendKey format")
	}
	// Transport errors may include a legacy URL with credentials.
	if err != nil {
		return "", errors.New("推送接口连接异常，受理状态未知")
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("推送接口返回 HTTP %d", r.StatusCode)
		if r.StatusCode >= 400 && r.StatusCode < 500 && r.StatusCode != 408 && r.StatusCode != 429 && r.StatusCode != 425 {
			return "", permanent(msg)
		}
		return "", errors.New(msg)
	}
	var result struct {
		Code      *int
		MessageID string `json:"message_id"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&result) != nil {
		return "", errors.New("推送接口未确认受理")
	}
	if parts != nil {
		if result.MessageID == "" {
			return "", errors.New("Max 未返回消息编号")
		}
		return result.MessageID, nil
	}
	if result.Code == nil {
		return "", errors.New("兼容接口未返回受理状态")
	}
	if *result.Code != 0 {
		return "", permanent(fmt.Sprintf("推送未受理，返回码 %d", *result.Code))
	}
	return "", nil
}
