package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

const (
	up      = "正常"
	down    = "异常"
	unknown = "未知"
)

type probe struct {
	State string
	MS    int64
}
type reading struct {
	At, Uptime int64
	Probes     map[string]probe
	Firmware   string
	CloudState string
	PauseUntil int64
}

// No redirects, environment proxy, or reusing a connection opened before a failure.
var client = &http.Client{
	Timeout:       3500 * time.Millisecond,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768},
}

func status(ctx context.Context, c session) (p.Report, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Server+"/v1/status", strings.NewReader("null"))
	if err != nil {
		return p.Report{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return p.Report{}, err
	}
	defer res.Body.Close()
	var r p.Report
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 32768)).Decode(&r) != nil || r.Now <= 0 || r.Last < 0 {
		return p.Report{}, errors.New("云端状态不可用")
	}
	return r, nil
}

func httpProbe(ctx context.Context, target string, admin bool) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return unknown
	}
	res, err := client.Do(req)
	if err != nil {
		return down
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 400 || admin && (res.StatusCode == 401 || res.StatusCode == 403) {
		return up
	}
	return down
}

func checkWeb(ctx context.Context, targets []string) string {
	for _, target := range targets {
		if httpProbe(ctx, target, false) == up {
			return up
		}
	}
	return down
}
func checkDNS(ctx context.Context, targets []string) string {
	for _, name := range targets {
		q, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		addrs, err := net.DefaultResolver.LookupIPAddr(q, name)
		cancel()
		if err == nil && len(addrs) > 0 {
			return up
		}
	}
	return down
}
func checkIP(ctx context.Context, target string) string {
	d := net.Dialer{Timeout: 2500 * time.Millisecond}
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return down
	}
	conn.Close()
	return up
}

// A missing binary or insufficient ICMP permissions cannot prove a host is down.
func ping(ctx context.Context, ip string) string {
	cmd := exec.CommandContext(ctx, "ping", "-n", "-c", "1", "-W", "2", ip)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return up
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(string(out), "permitted") || strings.Contains(string(out), "denied") {
		return unknown
	}
	return down
}

var firmwareVersion = regexp.MustCompile("^[0-9]{1,4}[.][0-9]{1,4}[.][0-9]{1,6}$")

func parseVersion(src io.Reader, model string) string {
	var response struct {
		Code                 *int
		Hardware, RomVersion string
	}
	if json.NewDecoder(io.LimitReader(src, 16384)).Decode(&response) != nil || response.Code == nil || *response.Code != 0 ||
		model == "" || response.Hardware != model || !firmwareVersion.MatchString(response.RomVersion) {
		return ""
	}
	return response.RomVersion
}
func firmware(ctx context.Context, base, model string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"cgi-bin/luci/api/xqsystem/init_info", nil)
	if err != nil {
		return ""
	}
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return ""
	}
	return parseVersion(res.Body, model)
}

func hostUptime() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	s, _, _ := strings.Cut(string(b), ".")
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func collect(ctx context.Context, c config, s session) (reading, p.Report) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	r := reading{At: time.Now().Unix(), Uptime: hostUptime(), Probes: map[string]probe{}}
	var report p.Report
	base := "http://" + c.Gateway + "/"
	var wg sync.WaitGroup
	var mu sync.Mutex
	check := func(name string, fn func() string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			state := fn()
			elapsed := max(int64(1), time.Since(start).Milliseconds())
			mu.Lock()
			r.Probes[name] = probe{state, elapsed}
			mu.Unlock()
		}()
	}
	check("主路由管理页", func() string { return httpProbe(ctx, base, true) })
	check("网关 ICMP", func() string { return ping(ctx, c.Gateway) })
	check("DNS", func() string { return checkDNS(ctx, c.DNS) })
	check("外网 HTTPS", func() string { return checkWeb(ctx, c.HTTPS) })
	check("云端查询", func() string {
		data, err := status(ctx, s)
		if err != nil {
			return down
		}
		report = data
		// Clock skew must not pair a local outage with an unrelated cloud event.
		if data.Now < r.At-p.Threshold || data.Now > r.At+p.Threshold {
			return unknown
		}
		return up
	})
	if c.XiaomiModel != "" {
		wg.Add(1)
		go func() { defer wg.Done(); r.Firmware = firmware(ctx, base, c.XiaomiModel) }()
	}
	if c.Direct != "" {
		check("IP 直连", func() string { return checkIP(ctx, c.Direct) })
	}
	if c.PC != "" {
		check("电脑", func() string { return ping(ctx, c.PC) })
	}
	for i, ip := range c.Mesh {
		check(fmt.Sprintf("Mesh %d", i+1), func() string { return ping(ctx, ip) })
	}
	wg.Wait()
	if r.Probes["云端查询"].State != up {
		r.CloudState = unknown
		return r, p.Report{}
	}
	switch report.State {
	case "在线", "维护中", "离线", "监控中断", "等待确认", "等待新连接", "连接恢复中", "已禁用", "待重绑":
		r.CloudState = report.State
	default:
		r.CloudState = unknown
	}
	r.PauseUntil = report.PauseUntil
	return r, report
}
