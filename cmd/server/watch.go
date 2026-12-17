package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Independent observer. A local internet outage must not look like a cloud
// outage. No client or database credentials are needed by the observer.
type observer struct {
	failures, successes int
	alerted             bool
}

func (o *observer) step(ok, external bool, notify func(string, string) error) error {
	if ok {
		o.failures = 0
		o.successes++
		if o.alerted && o.successes >= 2 {
			if err := notify("🟢 NetPulse · 公网入口已恢复", "从外部连续两次访问监控服务成功。"); err != nil {
				return err
			}
			o.alerted = false
		}
		return nil
	}
	o.successes = 0
	if !external {
		o.failures = 0
		return nil
	}
	o.failures++
	if o.failures >= 4 && !o.alerted {
		if err := notify("🔴 NetPulse · 公网入口不可达", "从外部连续约 3 分钟无法访问监控服务，请检查公网服务器和 HTTPS 入口。"); err != nil {
			return err
		}
		o.alerted = true
	}
	return nil
}
func watch(dir string) error {
	endpoint, err := healthURL(os.Getenv("NETPULSE_URL"))
	if err != nil {
		return err
	}
	file := filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "admin.key")
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(string(data))
	if !maxKey.MatchString(key) {
		return errors.New("需要管理员 Max 凭据")
	}
	c := probeClient(false)
	marker := filepath.Join(dir, "alerted")
	_, err = os.Stat(marker)
	o := observer{alerted: err == nil}
	log.Print("外部监测已启动")
	var retry time.Time
	notify := func(title, body string) error {
		if time.Now().Before(retry) {
			return errors.New("等待重试")
		}
		id, e := sendWithID(key, title, body)
		if e != nil {
			retry = time.Now().Add(10 * time.Minute)
			return e
		}
		log.Printf("管理员通知已受理 消息ID=%q %s", id, title)
		return nil
	}
	for {
		ok := checkHTTP(c, endpoint, true)
		external := !ok && checkHTTP(c, "https://max.ft07.com/", false) && checkHTTP(c, "https://www.aliyun.com/", false)
		before := o.alerted
		if !ok {
			log.Printf("公网入口检查异常，其他站点可达=%t", external)
		}
		if err = o.step(ok, external, notify); err != nil {
			log.Print(err)
		}
		if before != o.alerted {
			if o.alerted {
				err = os.WriteFile(marker, []byte("1"), 0600)
			} else {
				err = os.Remove(marker)
			}
			if err != nil {
				return err
			}
		}
		time.Sleep(time.Minute)
	}
}
