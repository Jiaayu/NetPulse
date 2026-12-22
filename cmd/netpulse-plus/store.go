package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS samples(at INTEGER PRIMARY KEY, data BLOB NOT NULL, healthy INTEGER NOT NULL, muted INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS state(id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS reports(
 start INTEGER PRIMARY KEY, settled INTEGER NOT NULL, data BLOB NOT NULL,
 delivery TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS outbox ON reports(delivery,due);
`

func openStore(dir string, init bool) (*sql.DB, error) {
	path := filepath.Join(dir, "plus.db")
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
			return nil, errors.New("请检查 plus.db 类型及权限（600）")
		}
	} else if errors.Is(err, os.ErrNotExist) && init {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000"); err == nil && init {
		_, err = db.Exec(schema)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func saveReport(tx *sql.Tx, a analysis, notify bool) error {
	mode := "local"
	if a.Muted {
		mode = "muted"
	} else if notify && (!a.Gap || a.Heart.End != 0 || a.Confirmed) {
		mode = "pending"
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR IGNORE INTO reports(start,settled,data,delivery) VALUES(?,?,?,?)", a.Start, a.Settled, raw, mode)
	return err
}

// When only the heartbeat process failed, the home probes may all be green.
// Require local samples on both sides and never resend an overlapping event.
func reconcile(tx *sql.Tx, r reading, report p.Report, notify bool) error {
	for _, i := range report.Recent {
		if i.End <= i.Start || i.Start <= 0 || i.End > r.At-p.Interval || i.End < r.At-3600 {
			continue
		}
		var related, prior int
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM reports WHERE start<=? AND settled>=?),
    EXISTS(SELECT 1 FROM samples WHERE at<=?)`, i.End+p.Interval, i.Start-p.Interval, i.Start).Scan(&related, &prior)
		if err != nil {
			return err
		}
		if related > 0 || prior == 0 {
			continue
		}
		var count, good, mute int64
		err = tx.QueryRow(`SELECT count(*),coalesce(sum(healthy),0),coalesce(max(muted),0)
   FROM samples WHERE at BETWEEN ? AND ?`, i.Start, i.End).Scan(&count, &good, &mute)
		if err != nil {
			return err
		}
		gap := count != good || count == 0 || count*p.Interval+45 < i.End-i.Start
		a := analysis{Start: i.Start, End: i.End, Settled: r.At, Heart: i, Gap: gap, Muted: mute != 0 || r.PauseUntil >= i.Start}
		if err = saveReport(tx, a, notify); err != nil {
			return err
		}
	}
	return nil
}

// Samples, the running incident, and the delivery queue commit together.
func record(db *sql.DB, r reading, report p.Report, notify bool) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw []byte
	var t tracker
	err = tx.QueryRow("SELECT data FROM state WHERE id=1").Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &t)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if r.At <= t.At {
		return nil
	}
	healthy := true
	for name, v := range r.signals() {
		if name != "心跳" && v.State != up {
			healthy = false
		}
	}
	muted := t.PauseUntil >= r.At || r.PauseUntil >= r.At || r.CloudState == "维护中"
	raw, err = json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO samples VALUES(?,?,?,?)", r.At, raw, healthy, muted); err != nil {
		return err
	}
	if a := t.step(r, report); a != nil {
		if err = saveReport(tx, *a, notify); err != nil {
			return err
		}
	}
	if t.Open == nil && r.Probes["云端查询"].State == up {
		if err = reconcile(tx, r, report, notify); err != nil {
			return err
		}
	}
	raw, err = json.Marshal(t)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR REPLACE INTO state VALUES(1,?)", raw); err != nil {
		return err
	}
	before := r.At - 30*86400
	if _, err = tx.Exec("DELETE FROM samples WHERE at<?", before); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM reports WHERE settled<?", before); err != nil {
		return err
	}
	// Never retry an interrupted in-flight submission with an unknown receipt.
	if _, err = tx.Exec("UPDATE reports SET delivery='unknown' WHERE delivery='sending' AND due<?", r.At-120); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE reports SET delivery='expired' WHERE delivery='pending' AND settled<?", r.At-86400); err != nil {
		return err
	}
	if !notify || muted {
		if _, err = tx.Exec("UPDATE reports SET delivery='muted' WHERE delivery='pending'"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func printSample(w io.Writer, r reading) {
	fmt.Fprintf(w, "%s　云端状态 %s", p.Date(r.At), r.CloudState)
	if r.Firmware != "" {
		fmt.Fprintf(w, "　固件 %s", r.Firmware)
	}
	fmt.Fprintln(w)
	var names []string
	for k := range r.Probes {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := r.Probes[k]
		fmt.Fprintf(w, "  %s　%s　%d ms\n", k, v.State, v.MS)
	}
}
func history(db *sql.DB, w io.Writer, samples bool, start int64) error {
	query := "SELECT data,delivery FROM reports ORDER BY start DESC LIMIT 20"
	var params []any
	if samples && start > 0 {
		query = "SELECT data,'' FROM samples WHERE at>=? AND at<? ORDER BY at"
		params = []any{start, start + 3600}
	} else if samples {
		query = "SELECT data,'' FROM samples ORDER BY at DESC LIMIT 10"
	}
	rows, err := db.Query(query, params...)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var raw []byte
		var mode string
		if err = rows.Scan(&raw, &mode); err != nil {
			return err
		}
		if samples {
			var r reading
			if err = json.Unmarshal(raw, &r); err != nil {
				return err
			}
			printSample(w, r)
		} else {
			var a analysis
			if err = json.Unmarshal(raw, &a); err != nil {
				return err
			}
			title, body := a.message()
			fmt.Fprintf(w, "%s [%s]\n%s\n\n", title, mode, body)
		}
		n++
	}
	if n == 0 {
		fmt.Fprintln(w, "暂无记录")
	}
	return rows.Err()
}
