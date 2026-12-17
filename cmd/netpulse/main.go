// Command netpulse sends heartbeats and queries a single subscription.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

type config struct{ Server, Token string }

var httpClient = &http.Client{
	Transport:     &http.Transport{IdleConnTimeout: 20 * time.Second},
	Timeout:       16 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func (c config) call(action string, body, result any) error {
	if !validURL(c.Server) {
		return errors.New("请输入 HTTPS 服务地址")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", c.Server+"/v1/"+action, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	r, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	switch r.StatusCode {
	case 200, 204:
		if result != nil {
			return json.NewDecoder(io.LimitReader(r.Body, 32768)).Decode(result)
		}
		return nil
	case 400:
		return errors.New("请检查 SendKey、名称（1 至 24 字）或维护时长（最多 30 天）")
	case 401:
		return errors.New("连接凭据无效")
	case 422:
		return errors.New("推送地址与 SendKey 不匹配，请从同一账号复制两项")
	case 409:
		if action == "register" || action == "rekey" {
			return errors.New("该 SendKey 已绑定另一台主机")
		}
		return errors.New("当前已离线，请先恢复连接")
	case 429:
		return errors.New("注册繁忙，请稍后重试")
	case 502:
		return errors.New("服务暂不可用或推送未确认，请检查服务日志及 SendKey")
	default:
		return fmt.Errorf("服务器返回 HTTP %d", r.StatusCode)
	}
}

func setup(dir, endpoint, name, pushURL string, input io.Reader) error {
	if !validURL(endpoint) {
		return errors.New("请输入 HTTPS 服务地址")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, "client.json")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("已有配置或目录不可读")
	}
	// Keep the same nonce if a registration response is lost in transit.
	binding := filepath.Join(dir, "binding")
	b, err := os.ReadFile(binding)
	if errors.Is(err, os.ErrNotExist) {
		b = make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return err
		}
		f, e := os.OpenFile(binding, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, err = f.Write(b)
		if e = f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return err
	}
	if len(b) != 32 {
		return errors.New("客户端绑定文件损坏")
	}
	line, err := bufio.NewReader(io.LimitReader(input, 512)).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	reg := p.Registration{Key: strings.TrimSpace(line), Binding: hex.EncodeToString(b), Name: name, PushURL: pushURL}
	c := config{Server: strings.TrimRight(endpoint, "/")}
	var session p.Session
	if err = c.call("register", reg, &session); err != nil {
		return err
	}
	if len(session.Token) != 64 {
		return errors.New("未收到连接凭据")
	}
	c.Token = session.Token
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func run(dir string, args []string) error {
	usage := errors.New("用法 netpulse [-state 目录] init 监控地址 [名称] [推送地址] | run | status | history | pause 30m | resume | rekey [推送地址] | reminders on|off")
	if len(args) == 0 {
		return usage
	}
	if args[0] == "init" {
		if len(args) < 2 || len(args) > 4 {
			return usage
		}
		name := "家中网络"
		if len(args) >= 3 {
			name = args[2]
		}
		var pushURL string
		if len(args) == 4 {
			pushURL = args[3]
		}
		if err := setup(dir, args[1], name, pushURL, os.Stdin); err != nil {
			return err
		}
		fmt.Println("绑定成功，请启动客户端服务。")
		return nil
	}
	var c config
	b, err := os.ReadFile(filepath.Join(dir, "client.json"))
	if err != nil {
		return fmt.Errorf("请先运行 init 或检查读取权限: %w", err)
	}
	if json.Unmarshal(b, &c) != nil || len(c.Token) != 64 || !validURL(c.Server) {
		return errors.New("客户端配置无效")
	}
	switch args[0] {
	case "reminders":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return usage
		}
		if err = c.call("reminders", map[string]bool{"Enabled": args[1] == "on"}, nil); err != nil {
			return err
		}
		fmt.Println("持续断网提醒", args[1])
	case "rekey":
		if len(args) > 2 {
			return usage
		}
		var pushURL string
		if len(args) == 2 {
			pushURL = args[1]
		}
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 512)).ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		key := strings.TrimSpace(line)
		if !strings.HasPrefix(key, "scx-") {
			return errors.New("请输入 Server酱 Max 的 scx- SendKey")
		}
		if err = c.call("rekey", map[string]string{"Key": key, "PushURL": pushURL}, nil); err != nil {
			return err
		}
		fmt.Println("已绑定 Server酱 Max，历史记录保持不变。")
	case "run":
		ticker := time.NewTicker(p.Interval * time.Second)
		defer ticker.Stop()
		var failed int
		for {
			if err := c.call("beat", nil, nil); err != nil {
				failed++
				if failed == 1 || failed%20 == 0 {
					log.Printf("连接失败 %d 次: %v", failed, err)
				}
			} else {
				if failed > 0 {
					log.Println("已重新连接")
				}
				failed = 0
			}
			<-ticker.C
		}
	case "status", "history":
		var r p.Report
		if err = c.call("status", nil, &r); err != nil {
			return err
		}
		p.Show(r, args[0] == "history")
	case "pause":
		if len(args) != 2 {
			return usage
		}
		d, err := time.ParseDuration(args[1])
		if err != nil || d < time.Second || d > 30*24*time.Hour {
			return usage
		}
		if err = c.call("pause", p.Pause{Seconds: int64(d / time.Second)}, nil); err != nil {
			return err
		}
		fmt.Println("已暂停告警", d)
	case "resume":
		if err = c.call("resume", nil, nil); err != nil {
			return err
		}
		fmt.Println("已结束维护")
	default:
		return usage
	}
	return nil
}

func main() {
	dir := flag.String("state", "/var/lib/netpulse", "client directory")
	flag.Parse()
	if err := run(*dir, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
