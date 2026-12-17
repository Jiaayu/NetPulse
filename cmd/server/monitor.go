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
func (u *user) disconnect(tx *sql.Tx, now, base int64) error {
	u.down = max(base, u.last, u.paused) + p.Interval/2
	if u.reminders {
		u.nextAlert = nextReminder(u.down, now)
	}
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
	body := fmt.Sprintf("断网时间（估计）  %s\n已连续 %d 秒未收到连接信号。\n请检查宽带、供电和主机，恢复后会再通知你。", moment(u.down), now-max(base, u.last, u.paused))
	if n >= 3 {
		u.unstable = u.down
		return u.notify(tx, "unstable", u.down, fmt.Sprintf("反复断网 · 10 分钟内 %d 次", n), fmt.Sprintf("最近断网时间（估计）  %s\n连接稳定 2 分钟后再通知你。", moment(u.down)))
	}
	return u.notify(tx, "offline", u.down, "可能已断网", body)
}

func (u *user) recover(tx *sql.Tx, now int64) error {
	_, err := tx.Exec("UPDATE incidents SET end=? WHERE user=? AND end=0", now, u.id)
	if err != nil {
		return err
	}
	u.since = now
	start := u.down
	u.down = 0
	u.nextAlert = 0
	brief, err := u.consolidate(tx, now, start)
	if err != nil {
		return err
	}
	if u.unstable != 0 {
		return nil
	}
	n, err := u.count(tx, dayStart(now))
	if err != nil {
		return err
	}
	kind, title, body := recoveryText(start, now, n, brief)
	return u.notify(tx, kind, start, title, body)
}

func (u *user) beat(tx *sql.Tx, now, boot int64) error {
	// A beat can arrive between the deadline and the next five-second sweep.
	var fault, base int64
	if err := tx.QueryRow("SELECT fault,baseline FROM service").Scan(&fault, &base); err != nil {
		return err
	}
	if u.expired(now, boot) && fault == 0 && now-base >= p.Threshold {
		if err := u.disconnect(tx, now, base); err != nil {
			return err
		}
	}
	if u.down != 0 {
		if err := u.recover(tx, now); err != nil {
			return err
		}
	}
	if u.unstable != 0 && now-u.since >= stableAfter {
		if err := u.notify(tx, "stable", u.since, "已稳定", "恢复时间  "+moment(u.since)+"\n连接已连续稳定 2 分钟。"); err != nil {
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
	if err := u.window(tx, now, now+seconds, "maintenance"); err != nil {
		return err
	}
	if seconds > 0 {
		u.paused = now + seconds
		u.unstable = 0
	} else if u.paused > now {
		u.paused = now
	}
	return u.save(tx)
}

const overdueFilter = " mode='active' AND down=0 AND max(last,paused)<=? AND (last>=? OR ?>=?)"

func (s *server) sweep(now int64) error {
	args := []any{now - p.Threshold, s.boot, now, s.boot + grace}
	var overdue, total, due int
	if err := s.db.QueryRow("SELECT count(*),(SELECT count(*) FROM users WHERE paused<=? AND mode='active' AND down=0),(SELECT count(*) FROM users WHERE mode='active' AND down>0 AND next_alert BETWEEN 1 AND ?) FROM users WHERE"+overdueFilter, append([]any{now, now}, args...)...).Scan(&overdue, &total, &due); err != nil {
		return err
	}
	if err := s.guard(now, overdue >= 2 && overdue*2 >= total); err != nil {
		return err
	}
	if overdue+due == 0 {
		return nil
	}
	return s.db.transaction(func(tx *sql.Tx) error {
		var fault, base int64
		if err := tx.QueryRow("SELECT fault,baseline FROM service").Scan(&fault, &base); err != nil {
			return err
		}
		if fault != 0 || now-base < p.Threshold {
			return nil
		}
		rows, err := tx.Query("SELECT "+fields+" FROM users WHERE ("+overdueFilter+") OR (mode='active' AND down>0 AND next_alert BETWEEN 1 AND ?)", append(args, now)...)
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
			if u.down != 0 {
				if err = u.remind(tx, now); err != nil {
					return err
				}
				continue
			}
			if err = u.disconnect(tx, now, base); err != nil {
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
	r.Reminders = u.reminders
	var fault, base int64
	if err := tx.QueryRow("SELECT fault,baseline FROM service").Scan(&fault, &base); err != nil {
		return r, err
	}
	switch {
	case u.mode == "disabled":
		r.State = "已禁用"
	case u.mode == "unbound":
		r.State = "待重绑"
	case fault > 0:
		r.State = "监控中断"
	case u.paused > now:
		r.State = "维护中"
		r.PauseUntil = u.paused
	case u.down != 0:
		r.State = "离线"
		r.Since = u.down
	case u.last < base:
		r.State = "等待新连接"
	case u.unstable != 0:
		r.State = "连接恢复中"
	case now-max(u.last, u.paused) >= p.Threshold:
		r.State = "等待确认"
	}
	var err error
	if r.Today, err = u.count(tx, dayStart(now)); err != nil {
		return r, err
	}
	if err = u.totals(tx, now, &r); err != nil {
		return r, err
	}
	err = tx.QueryRow("SELECT count(*) FILTER(WHERE due>=0), count(*) FILTER(WHERE due<0)+(SELECT count(*) FROM deliveries WHERE user=? AND outcome='失败') FROM outbox WHERE user=?", u.id, u.id).Scan(&r.Pending, &r.Failed)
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
