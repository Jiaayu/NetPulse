package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Only the status probe receives these credentials. The other probes must not
// send tokens or follow redirects, even when they refer to the same machine.
type session struct{ Server, Token string }
type config struct {
	Gateway     string
	Mesh        []string
	PC          string
	DNS         []string
	HTTPS       []string
	Direct      string
	XiaomiModel string
	Notify      bool
}

func privateFile(path string, limit int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > limit {
		return nil, errors.New("请检查私有文件、大小及权限（600）")
	}
	return os.ReadFile(path)
}

func readSession(dir string) (session, error) {
	var c session
	b, err := privateFile(filepath.Join(dir, "client.json"), 4096)
	if err == nil && json.Unmarshal(b, &c) == nil && validHTTPS(c.Server) && len(c.Token) == 64 {
		if _, err = hex.DecodeString(c.Token); err == nil {
			return c, nil
		}
	}
	return session{}, errors.New("请先完成 netpulse init 并检查 client.json 的权限和内容")
}

func validHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(raw, "?#")
}

var hostname = regexp.MustCompile("^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$")

func validDNS(name string) bool {
	if len(name) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !hostname.MatchString(label) {
			return false
		}
	}
	return true
}

func readConfig(path string) (config, error) {
	var c config
	b, err := privateFile(path, 16384)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return c, errors.New("请检查 plus.json 的 JSON 格式和字段名")
	}
	if len(c.Mesh) > 8 || len(c.HTTPS) < 1 || len(c.HTTPS) > 3 || len(c.DNS) < 1 || len(c.DNS) > 3 {
		return c, errors.New("请配置 1 至 3 个 HTTPS 和 DNS 检测点，最多 8 个 Mesh 节点")
	}
	ips := append([]string{c.Gateway}, c.Mesh...)
	if c.PC != "" {
		ips = append(ips, c.PC)
	}
	seen := map[string]bool{}
	for _, ip := range ips {
		a, e := netip.ParseAddr(ip)
		if e != nil || !a.Is4() || !a.IsPrivate() || seen[ip] {
			return c, errors.New("Gateway、Mesh 和 PC 需使用不同的私有 IPv4 地址")
		}
		seen[ip] = true
	}
	for _, s := range c.HTTPS {
		if !validHTTPS(s) {
			return c, errors.New("HTTPS 检测点不接受登录信息、查询参数或片段")
		}
	}
	for _, s := range c.DNS {
		if !validDNS(s) {
			return c, errors.New("DNS 检测点需要域名")
		}
	}
	if c.Direct != "" {
		a, e := netip.ParseAddrPort(c.Direct)
		if e != nil || a.Port() == 0 || a.Addr().Zone() != "" || !a.Addr().IsGlobalUnicast() {
			return c, errors.New("Direct 需要 IP 和端口")
		}
	}
	if c.XiaomiModel != "" && !hostname.MatchString(c.XiaomiModel) {
		return c, errors.New("请检查 XiaomiModel")
	}
	return c, nil
}
