package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

func command(dir string, args []string) error {
	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "backup", "restore", "verify":
		return backupCommand(dir, args)
	case "watch":
		return watch(dir)
	case "disable", "enable", "unbind", "delete", "reminders":
		if _, err := os.Stat(filepath.Join(dir, "monitor.db")); err != nil {
			return err
		}
		db, err := sql.Open("sqlite", filepath.Join(dir, "monitor.db")+"?mode=rw&_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
		if err != nil {
			return err
		}
		defer db.Close()
		return (&store{DB: db}).manage(args, epoch())
	default:
		return query(dir, args[0], args[1:]...)
	}
}

var shortID = regexp.MustCompile("^[0-9a-f]{8}$")

func (s *store) manage(args []string, now int64) error {
	op := args[0]
	if len(args) < 2 || !shortID.MatchString(args[1]) {
		return errors.New("请指定 users 列出的 8 位用户 ID")
	}
	switch op {
	case "delete":
		if len(args) != 3 || args[2] != "--confirm" {
			return errors.New("永久删除用户、绑定和历史需在命令末尾加 --confirm")
		}
	case "reminders":
		if len(args) != 3 || (args[2] != "on" && args[2] != "off") {
			return errors.New("用法 reminders 用户ID on|off")
		}
	default:
		if len(args) != 2 {
			return errors.New("参数不正确")
		}
	}
	err := s.transaction(func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM users WHERE substr(id,1,8)=?", args[1]).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("用户不存在或 ID 不唯一")
		}
		var u user
		if err := u.scan(tx.QueryRow("SELECT "+fields+" FROM users WHERE substr(id,1,8)=?", args[1])); err != nil {
			return err
		}
		if op == "delete" {
			for _, table := range []string{"outbox", "deliveries", "exclusions", "incidents", "sendkeys"} {
				if _, err := tx.Exec("DELETE FROM "+table+" WHERE user=?", u.id); err != nil {
					return err
				}
			}
			_, err := tx.Exec("DELETE FROM users WHERE id=?", u.id)
			return err
		}
		if op == "reminders" {
			return u.setReminders(tx, now, args[2] == "on")
		}
		switch op {
		case "enable":
			if u.mode != "disabled" {
				return errors.New("仅可启用已禁用的用户")
			}
			if err := u.window(tx, now, now, "disabled"); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE users SET mode='active',paused=? WHERE id=?", now, u.id)
			return err
		case "disable", "unbind":
			if u.mode == "unbound" || (op == "disable" && u.mode != "active") {
				return errors.New("请检查当前用户状态")
			}
			mode := "disabled"
			if op == "unbind" {
				mode = "unbound"
				if _, err := tx.Exec("UPDATE users SET auth=?,binding=? WHERE id=?", newEvent(), newEvent(), u.id); err != nil {
					return err
				}
			}
			if err := u.window(tx, now, 0, mode); err != nil {
				return err
			}
			if _, err := tx.Exec("DELETE FROM outbox WHERE user=?", u.id); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE incidents SET end=? WHERE user=? AND end=0", now, u.id); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE users SET mode=?,down=0,next_alert=0,paused=0,unstable=0 WHERE id=?", mode, u.id)
			return err
		}
		return errors.New("不支持的操作")
	})
	if err == nil {
		fmt.Printf("用户 %s 已执行 %s\n", args[1], op)
	}
	return err
}

// An explicit operator unbind revokes the previous token. Only possession of
// the original SendKey can reactivate the account and its incident history.
func (s *server) rebind(id, binding, name, key, token string) error {
	if err := s.immediate(notice{uid: id, name: name, event: newEvent(), kind: "rebind", title: name + "已重新绑定"}, key, "监控将从新主机接收信号。"); err != nil {
		return err
	}
	now := s.now()
	return s.db.transaction(func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE users SET mode='active',binding=?,auth=?,encrypted=?,last=?,since=? WHERE id=? AND mode='unbound'", binding, mac(s.db.secret, "auth/"+token), s.db.cipher.Seal(nil, nil, []byte(key), []byte(id)), now, now, id)
		if err != nil {
			return err
		}
		if n, e := res.RowsAffected(); e != nil || n != 1 {
			return errors.New("用户状态已变化")
		}
		return (&user{id: id}).window(tx, now, now, "unbound")
	})
}
