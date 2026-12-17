package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

func newEvent() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var delays = []int64{10, 30, 60, 120, 300, 600, 1800, 3600}

type notice struct {
	seq, incident                       int64
	tries                               int
	event, uid, name, kind, title, body string
	encrypted                           []byte
}
type result struct {
	provider string
	elapsed  int64
	err      error
}

func (s *server) transmit(key, title, body string) result {
	start := time.Now()
	var id string
	var err error
	if s.push != nil {
		err = s.push(key, title, body)
	} else {
		id, err = sendWithID(key, title, body)
	}
	return result{id, time.Since(start).Milliseconds(), err}
}
func (n notice) record(tx *sql.Tx, at int64, status string, r result) error {
	detail := ""
	if r.err != nil {
		detail = r.err.Error()
	}
	_, err := tx.Exec(`INSERT INTO deliveries(user,name,event,kind,title,at,outcome,provider,elapsed,detail) VALUES(?,?,?,?,?,?,?,?,?,?)`, n.uid, n.name, n.event, n.kind, n.title, at, status, r.provider, r.elapsed, detail)
	return err
}
func (n notice) logResult(status string, r result) {
	log.Printf("用户=%.8s 名称=%q 事件=%s 类型=%s 状态=%s 消息ID=%q 耗时=%dms 尝试=%d 错误=%v", n.uid, n.name, n.event, n.kind, status, r.provider, r.elapsed, n.tries+1, r.err)
}

// Claim only the oldest deliverable message of each account. The lease allows
// another worker to recover after a crash without holding SQLite during HTTPS.
func (s *server) claim(now int64) (notice, error) {
	var n notice
	err := s.db.transaction(func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT o.seq,o.user,u.name,o.title,o.body,o.tries,u.encrypted,o.event,o.kind,o.incident
 FROM outbox o JOIN users u ON o.user=u.id
 WHERE o.due BETWEEN 0 AND ? AND u.mode='active' AND NOT EXISTS (
 SELECT 1 FROM outbox b WHERE b.user=o.user AND b.seq<o.seq AND b.due>=0)
 ORDER BY o.seq LIMIT 1`, now).Scan(&n.seq, &n.uid, &n.name, &n.title, &n.body, &n.tries, &n.encrypted, &n.event, &n.kind, &n.incident)
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE outbox SET sending=1,due=? WHERE event=?", now+45, n.event)
		return err
	})
	return n, err
}

func (s *server) deliver(now int64) (bool, error) {
	n, err := s.claim(now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key, err := s.db.cipher.Open(nil, nil, n.encrypted, []byte(n.uid))
	var r result
	if err != nil {
		r.err = permanent("无法解密用户凭据")
	} else {
		r = s.transmit(string(key), n.title, n.body)
	}
	at := s.now()
	status := "已受理"
	err = s.db.transaction(func(tx *sql.Tx) error {
		// A key rotation, a deletion or a suspension can cancel a queued item.
		var exists int
		if e := tx.QueryRow("SELECT count(*) FROM outbox WHERE event=?", n.event).Scan(&exists); e != nil {
			return e
		}
		if exists == 0 {
			status = "已取消"
			return nil
		}
		if r.err != nil {
			var fatal permanentError
			var ended int
			if n.kind == "offline" || n.kind == "reminder" {
				if e := tx.QueryRow("SELECT count(*) FROM incidents WHERE user=? AND start=? AND end>0", n.uid, n.incident).Scan(&ended); e != nil {
					return e
				}
			}
			if ended != 0 {
				status = "已过期"
				if n.kind == "offline" {
					if _, e := tx.Exec("UPDATE outbox SET kind='brief', title=? WHERE user=? AND incident=? AND kind='recovery'", heading("brief", n.name, "曾中断，现已恢复"), n.uid, n.incident); e != nil {
						return e
					}
				}
			} else if !errors.As(r.err, &fatal) && n.tries < len(delays) {
				status = "等待重试"
				if _, e := tx.Exec("UPDATE outbox SET tries=tries+1,due=?,sending=0 WHERE event=?", at+delays[n.tries], n.event); e != nil {
					return e
				}
			} else {
				status = "失败"
			}
		}
		if e := n.record(tx, at, status, r); e != nil {
			return e
		}
		if status != "等待重试" {
			_, e := tx.Exec("DELETE FROM outbox WHERE event=?", n.event)
			return e
		}
		return nil
	})
	if err == nil {
		n.logResult(status, r)
	}
	return true, err
}

// Replace unsent offline messages with a single retrospective summary. An
// in-flight delivery is resolved by deliver once its response is known.
func (u *user) consolidate(tx *sql.Tx, now, start int64) (bool, error) {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM outbox WHERE user=? AND incident=? AND kind='offline' AND sending=0`, u.id, start).Scan(&n); err != nil {
		return false, err
	}
	_, err := tx.Exec(`INSERT INTO deliveries(user,name,event,kind,title,at,outcome,provider,elapsed,detail)
 SELECT user,?,event,kind,title,?,'已合并','',0,'' FROM outbox WHERE user=? AND incident=? AND kind IN ('offline','reminder') AND sending=0`, u.name, now, u.id, start)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec("DELETE FROM outbox WHERE user=? AND incident=? AND kind IN ('offline','reminder') AND sending=0", u.id, start)
	return n > 0, err
}

func (s *server) immediate(n notice, key, body string) error {
	n.title = heading(n.kind, n.name, strings.TrimPrefix(n.title, n.name))
	r := s.transmit(key, n.title, body)
	status := "已受理"
	if r.err != nil {
		status = "失败"
	}
	n.logResult(status, r)
	if err := s.db.transaction(func(tx *sql.Tx) error { return n.record(tx, s.now(), status, r) }); err != nil {
		return fmt.Errorf("记录推送结果失败: %w", err)
	}
	return r.err
}
