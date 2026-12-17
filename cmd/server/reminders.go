package main

import (
	"database/sql"
	"fmt"
)

func nextReminder(start, now int64) int64 {
	elapsed := now - start
	switch {
	case elapsed < 1800:
		return start + 1800
	case elapsed < 7200:
		return start + 7200
	default:
		return start + 7200 + ((elapsed-7200)/43200+1)*43200
	}
}

func (u *user) setReminders(tx *sql.Tx, now int64, on bool) error {
	u.reminders = on
	u.nextAlert = 0
	if on && u.down > 0 {
		u.nextAlert = nextReminder(u.down, now)
	}
	if !on {
		if _, err := tx.Exec("DELETE FROM outbox WHERE user=? AND kind='reminder' AND sending=0", u.id); err != nil {
			return err
		}
	}
	return u.save(tx)
}

func (u *user) remind(tx *sql.Tx, now int64) error {
	if _, err := tx.Exec("DELETE FROM outbox WHERE user=? AND kind='reminder' AND sending=0", u.id); err != nil {
		return err
	}
	title := "仍未恢复"
	if now-u.down >= 7200 {
		title = "已长时间离线"
	}
	duration := length((now - u.down) / 60 * 60)
	body := fmt.Sprintf("断网时间（估计）  %s\n已持续约 %s，请检查宽带、供电和主机。", moment(u.down), duration)
	if err := u.notify(tx, "reminder", u.down, title+" · 约 "+duration, body); err != nil {
		return err
	}
	u.nextAlert = nextReminder(u.down, now)
	return u.save(tx)
}
