package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	p "github.com/Jiaayu/NetPulse/internal/protocol"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func probeClient(local bool) *http.Client {
	tr := &http.Transport{DisableKeepAlives: true}
	if local {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
		}
	}
	return &http.Client{Transport: tr, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func checkHTTP(c *http.Client, addr string, health bool) bool {
	resp, err := c.Head(addr)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if health {
		return resp.StatusCode == 204 && resp.Header.Get("X-NetPulse") == "ok"
	}
	return true
}

func healthURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("需要 HTTPS 监控地址")
	}
	return strings.TrimRight(raw, "/") + "/v1/health", nil
}

func localProbe(endpoint string) func() string {
	local := probeClient(true)
	external := probeClient(false)
	return func() string {
		if !checkHTTP(local, endpoint, true) {
			return "HTTPS 入口、证书或反向代理检查失败"
		}
		if !checkHTTP(external, "https://max.ft07.com/", false) {
			if !checkHTTP(external, "https://www.aliyun.com/", false) {
				return "云端外网连接异常"
			}
			log.Print("无法访问 Server酱 Max，保留家庭网络监控")
		}
		return ""
	}
}

func (s *server) notifyAdmin(tx *sql.Tx, kind, body string) error {
	if s.admin == "" {
		return nil
	}
	var u user
	err := u.scan(tx.QueryRow("SELECT "+fields+" FROM users WHERE substr(id,1,8)=? AND mode='active'", s.admin))
	if errors.Is(err, sql.ErrNoRows) {
		log.Print("管理员未绑定")
		return nil
	}
	if err != nil {
		return err
	}
	u.name = "NetPulse "
	event := "service"
	if strings.Contains(kind, "恢复") {
		event = "stable"
	}
	return u.notify(tx, event, 0, kind, body)
}

// Record gaps between successful service checks. Never charge service downtime
// to subscribers. Give each online user a full interval to reconnect.
func (s *server) healthTransition(now int64, reason string) error {
	return s.db.transaction(func(tx *sql.Tx) error {
		var seen, fault int64
		if err := tx.QueryRow("SELECT seen,fault FROM service").Scan(&seen, &fault); err != nil {
			return err
		}
		switch {
		case reason != "" && fault == 0:
			start := now
			if seen > 0 {
				start = min(now, seen)
			}
			if _, err := tx.Exec("INSERT INTO exclusions(user,kind,start) VALUES('','service',?)", start); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE service SET fault=?", start); err != nil {
				return err
			}
			log.Printf("监控中断 %s", reason)
			if err := s.notifyAdmin(tx, "监控服务异常", reason+"。已暂停新增家庭断网告警。"); err != nil {
				return err
			}
		case reason == "" && fault != 0:
			if _, err := tx.Exec("UPDATE exclusions SET end=? WHERE user='' AND end=0", now); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE service SET baseline=?,fault=0", now); err != nil {
				return err
			}
			log.Print("监控服务已恢复")
			if err := s.notifyAdmin(tx, "监控服务已恢复", fmt.Sprintf("本次监控中断约 %d 秒，已恢复监测。", now-fault)); err != nil {
				return err
			}
		case reason == "" && seen > 0 && now-seen > 65:
			if _, err := tx.Exec("INSERT INTO exclusions(user,kind,start,end) VALUES('','service',?,?)", seen, now); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE service SET baseline=?", now); err != nil {
				return err
			}
			log.Printf("服务检查曾中断 %d 秒", now-seen)
		}
		if seen == 0 || dayStart(now) != dayStart(seen) {
			if _, err := tx.Exec("DELETE FROM deliveries WHERE at<?", now-90*86400); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE service SET seen=?", now)
		return err
	})
}

// Called both from scheduled sweeps and on late beats. A probe runs outside
// SQLite; it can safely query our own health endpoint through the proxy.
func (s *server) guard(now int64, batch bool) error {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.probe == nil {
		if batch && !s.connected() {
			return errors.New("上游网络异常，暂缓批量告警")
		}
		return nil
	}
	if now-s.lastCheck < 30 && !batch && s.lastFault == 0 {
		return nil
	}
	if now-s.lastCheck < 5 && s.lastCheck != 0 {
		if s.lastFault > 0 {
			return errors.New("正在核实服务故障")
		}
		return nil
	}
	reason := s.probe()
	s.lastCheck = now
	if reason != "" && s.lastFault == 0 {
		s.lastFault = now
		return errors.New("正在复核 " + reason)
	}
	if err := s.healthTransition(now, reason); err != nil {
		s.lastCheck = 0
		return err
	}
	if reason == "" {
		s.lastFault = 0
	} else {
		s.lastFault = now
	}
	return nil
}

func (s *server) checkLate(token string, now int64) bool {
	var late int
	hash := mac(s.db.secret, "auth/"+token)
	err := s.db.QueryRow("SELECT count(*) FROM users WHERE auth=? AND mode='active' AND down=0 AND max(last,paused)<=?", hash, now-p.Threshold).Scan(&late)
	if err != nil || late == 0 {
		return false
	}
	var total int
	if s.db.QueryRow("SELECT count(*) FROM users WHERE mode='active' AND down=0 AND max(last,paused)<=?", now-p.Threshold).Scan(&total) != nil {
		return false
	}
	return s.guard(now, total >= 2) != nil
}
