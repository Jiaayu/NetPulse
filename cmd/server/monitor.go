package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

const (
	grace       = 120
	stableAfter = 120
)

var errOffline = errors.New("offline")

func dayStart(now int64) int64 {
	t := time.Unix(now, 0).In(p.Zone)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, p.Zone).Unix()
}

func (u *user) count(tx *sql.Tx, since int64) (int, error) {
	var n int
	err := tx.QueryRow("SELECT count(*) FROM incidents WHERE user=? AND start>=?", u.id, since).Scan(&n)
	return n, err
}

// The last successful sample and the first missed sample bound the estimated
// outage start. A maintenance window establishes a fresh baseline.
func (u *user) expired(now, boot int64) bool {
	return u.down == 0 && now-max(u.last, u.paused) >= p.Threshold && (u.last >= boot || now >= boot+grace)
}
func (u *user) disconnect(tx *sql.Tx, now int64) error {
	u.down = max(u.last, u.paused) + p.Interval/2
	if _, err := tx.Exec("INSERT INTO incidents(user,start) VALUES(?,?)", u.id, u.down); err != nil {
		return err
	}
	if u.unstable != 0 {
		return nil
	}
	n, err := u.count(tx, now-600)
	if err != nil {
		return err
	}
	body := fmt.Sprintf("断网时间（估计） %s\n已超过 %d 秒未收到连接信号，请检查宽带、供电和主机。", p.Date(u.down), p.Threshold)
	if n >= 3 {
		u.unstable = u.down
		return u.notify(tx, "反复断网", fmt.Sprintf("10 分钟内已断网 %d 次。网络稳定 2 分钟后再通知你。\n最近一次断网时间（估计） %s", n, p.Date(u.down)))
	}
	return u.notify(tx, "可能已断网", body)
}

func (u *user) recover(tx *sql.Tx, now int64) error {
	_, err := tx.Exec("UPDATE incidents SET end=? WHERE user=? AND end=0", now, u.id)
	if err != nil {
		return err
	}
	u.since = now
	start := u.down
	u.down = 0
	if u.unstable != 0 {
		return nil
	}
	n, err := u.count(tx, dayStart(now))
	if err != nil {
		return err
	}
	return u.notify(tx, "已恢复", fmt.Sprintf("断网时间（估计） %s\n恢复时间 %s\n本次约中断 %s，今天共断网 %d 次。", p.Date(start), p.Date(now), p.Duration(now-start), n))
}

func (u *user) beat(tx *sql.Tx, now, boot int64) error {
	// A beat can arrive between the deadline and the next five-second sweep.
	if u.expired(now, boot) {
		if err := u.disconnect(tx, now); err != nil {
			return err
		}
	}
	if u.down != 0 {
		if err := u.recover(tx, now); err != nil {
			return err
		}
	}
	if u.unstable != 0 && now-u.since >= stableAfter {
		if err := u.notify(tx, "已稳定", "恢复时间 "+p.Date(u.since)+"\n连接已连续稳定 2 分钟。"); err != nil {
			return err
		}
		u.unstable = 0
	}
	u.last = now
	return u.save(tx)
}

func (u *user) pause(tx *sql.Tx, now, seconds int64) error {
	if u.down != 0 {
		return errOffline
	}
	if seconds > 0 {
		u.paused = now + seconds
		u.unstable = 0
	} else if u.paused > now {
		u.paused = now
	}
	return u.save(tx)
}

// Check connectivity outside the write transaction when several clients
// disappear together. Re-read the current rows afterwards to avoid stale alerts.
func (s *server) sweep(now int64) error {
	const filter = " down=0 AND max(last,paused)<=? AND (last>=? OR ?>=?)"
	args := []any{now - p.Threshold, s.boot, now, s.boot + grace}
	var overdue, total int
	if err := s.db.QueryRow("SELECT count(*),(SELECT count(*) FROM users WHERE paused<=?) FROM users WHERE"+filter, append([]any{now}, args...)...).Scan(&overdue, &total); err != nil {
		return err
	}
	if overdue == 0 {
		return nil
	}
	if overdue >= 3 && overdue*2 >= total && !s.connected() {
		return errors.New("上游网络异常，暂缓批量告警")
	}
	return s.db.transaction(func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT "+fields+" FROM users WHERE"+filter, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var list []user
		for rows.Next() {
			var u user
			if err = u.scan(rows); err != nil {
				return err
			}
			list = append(list, u)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		for _, u := range list {
			if err = u.disconnect(tx, now); err != nil {
				return err
			}
			if err = u.save(tx); err != nil {
				return err
			}
		}
		return nil
	})
}

func (u *user) report(tx *sql.Tx, now int64) (p.Report, error) {
	r := p.Report{Name: u.name, State: "在线", Now: now, Last: u.last, Since: u.since}
	switch {
	case u.paused > now:
		r.State = "维护中"
		r.PauseUntil = u.paused
	case u.down != 0:
		r.State = "离线"
		r.Since = u.down
	case u.unstable != 0:
		r.State = "连接恢复中"
	case now-max(u.last, u.paused) >= p.Threshold:
		r.State = "等待确认"
	}
	t := time.Unix(now, 0).In(p.Zone)
	month := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, p.Zone).Unix()
	r.Observed = max(0, now-max(month, u.created))
	var err error
	if r.Today, err = u.count(tx, dayStart(now)); err != nil {
		return r, err
	}
	err = tx.QueryRow(`SELECT count(*) FILTER(WHERE start>=?),
 COALESCE(sum(max(0,(CASE WHEN end=0 THEN ? ELSE end END)-max(?,start))),0)
 FROM incidents WHERE user=? AND (end=0 OR end>?)`, month, now, month, u.id, month).Scan(&r.Month, &r.DownTime)
	if err != nil {
		return r, err
	}
	err = tx.QueryRow("SELECT count(*) FILTER(WHERE due>=0),count(*) FILTER(WHERE due<0) FROM outbox WHERE user=?", u.id).Scan(&r.Pending, &r.Failed)
	if err != nil {
		return r, err
	}
	rows, err := tx.Query("SELECT start,end FROM incidents WHERE user=? ORDER BY start DESC LIMIT 10", u.id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry p.Incident
		if err = rows.Scan(&entry.Start, &entry.End); err != nil {
			return r, err
		}
		r.Recent = append(r.Recent, entry)
	}
	return r, rows.Err()
}
