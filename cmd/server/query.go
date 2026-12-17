package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

func query(dir, action string, flags ...string) error {
	switch action {
	case "users", "status", "stats", "notifications", "history":
	default:
		return errors.New("用法 netpulse-server users|status|history|notifications|stats [--today|--month] [--id=用户ID]")
	}
	now := epoch()
	var from int64
	var id string
	if action == "stats" {
		from = monthStart(now)
	}
	for _, flag := range flags {
		switch {
		case flag == "--today" && action != "stats":
			from = dayStart(now)
		case flag == "--month":
			from = monthStart(now)
		case strings.HasPrefix(flag, "--id=") && shortID.MatchString(flag[5:]):
			id = flag[5:]
		default:
			return errors.New("请检查筛选参数")
		}
	}
	file := filepath.Join(dir, "monitor.db")
	if _, err := os.Stat(file); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", file+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if action == "notifications" {
		rows, e := tx.Query(`SELECT at,substr(user,1,8),name,event,kind,title,outcome,provider,elapsed,detail FROM deliveries WHERE at>=? AND (?='' OR substr(user,1,8)=?) ORDER BY at DESC,id DESC`, from, id, id)
		if e != nil {
			return e
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			var at, ms int64
			var uid, name, event, kind, title, status, provider, detail string
			if err = rows.Scan(&at, &uid, &name, &event, &kind, &title, &status, &provider, &ms, &detail); err != nil {
				return err
			}
			fmt.Printf("%s  %s  %s  %s  事件=%s", p.Date(at), uid, title, status, event)
			if provider != "" {
				fmt.Printf("  消息ID=%s", provider)
			}
			if ms >= 0 && status != "已合并" {
				fmt.Printf("  %dms", ms)
			}
			if detail != "" {
				fmt.Printf("  %s", detail)
			}
			fmt.Println()
			n++
		}
		if n == 0 {
			fmt.Println("该时段没有推送记录")
		}
		return rows.Err()
	}
	rows, err := tx.Query("SELECT "+fields+" FROM users WHERE ?='' OR substr(id,1,8)=? ORDER BY created", id, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var users []user
	for rows.Next() {
		var u user
		if err = u.scan(rows); err != nil {
			return err
		}
		users = append(users, u)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(users) == 0 {
		fmt.Println("未找到用户")
	}
	for _, u := range users {
		r, e := u.report(tx, now)
		if e != nil {
			return e
		}
		fmt.Printf("%.8s  ", u.id)
		switch action {
		case "users":
			setting := "关闭"
			if u.reminders {
				setting = "开启"
			}
			fmt.Printf("%s  %s  注册 %s  最近连接 %s  持续提醒%s\n", u.name, r.State, p.Date(u.created), p.Date(u.last), setting)
		case "history":
			if from > 0 {
				r.Recent = nil
				items, e := tx.Query("SELECT start,end FROM incidents WHERE user=? AND (end=0 OR end>?) ORDER BY start DESC", u.id, from)
				if e != nil {
					return e
				}
				for items.Next() {
					var x p.Incident
					if e = items.Scan(&x.Start, &x.End); e != nil {
						items.Close()
						return e
					}
					r.Recent = append(r.Recent, x)
				}
				items.Close()
				if e = items.Err(); e != nil {
					return e
				}
			}
			p.Show(r, true)
		case "stats":
			fmt.Printf("%s  本月有效监测 %s  已排除 %s  中断 %d 次  约 %s", u.name, p.Duration(r.Observed), p.Duration(r.Excluded), r.Month, p.Duration(r.DownTime))
			if r.Observed > 0 {
				fmt.Printf("  在线率 %.3f%%", 100*(1-float64(r.DownTime)/float64(r.Observed)))
			}
			fmt.Println()
		default:
			p.Show(r, false)
		}
	}
	if action == "history" && id == "" {
		gaps, e := tx.Query("SELECT start,end FROM exclusions WHERE user='' AND (end=0 OR end>?) ORDER BY start DESC", from)
		if e != nil {
			return e
		}
		defer gaps.Close()
		for gaps.Next() {
			var a, b int64
			if e = gaps.Scan(&a, &b); e != nil {
				return e
			}
			end := "尚未恢复"
			if b > 0 {
				end = p.Date(b)
			}
			fmt.Printf("监控服务中断  %s → %s\n", p.Date(a), end)
		}
		return gaps.Err()
	}
	return nil
}
