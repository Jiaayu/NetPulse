package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

// Administrative queries run locally without an HTTP administration endpoint.
func query(dir, action string) error {
	if action != "status" && action != "history" {
		return errors.New("用法 netpulse-server status | history")
	}
	file := filepath.Join(dir, "monitor.db")
	if _, err := os.Stat(file); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", file)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA query_only=ON; PRAGMA busy_timeout=3000"); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("SELECT " + fields + " FROM users ORDER BY created")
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
		fmt.Println("尚无用户")
	}
	for _, u := range users {
		r, err := u.report(tx, epoch())
		if err != nil {
			return err
		}
		fmt.Printf("%s  ", u.id[:8])
		p.Show(r, action == "history")
	}
	return nil
}
