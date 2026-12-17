package main

import (
	"database/sql"
	p "github.com/Jiaayu/NetPulse/internal/protocol"
	"time"
)

type span struct{ start, end int64 }

// The source query is ordered, so coincident maintenance and platform outages
// can be counted once without summing every individual second.
func exclusions(tx *sql.Tx, id string, from, to int64) ([]span, error) {
	rows, err := tx.Query(`SELECT max(?,start),min(?,CASE WHEN end=0 THEN ? ELSE end END)
 FROM exclusions WHERE (user=? OR user='') AND start<? AND (end=0 OR end>?) ORDER BY start`, from, to, to, id, to, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []span
	for rows.Next() {
		var x span
		if err = rows.Scan(&x.start, &x.end); err != nil {
			return nil, err
		}
		if x.end <= x.start {
			continue
		}
		i := len(out) - 1
		if i >= 0 && x.start <= out[i].end {
			out[i].end = max(out[i].end, x.end)
		} else {
			out = append(out, x)
		}
	}
	return out, rows.Err()
}
func measured(from, to int64, skip []span) int64 {
	d := to - from
	for _, x := range skip {
		d -= max(0, min(to, x.end)-max(from, x.start))
	}
	return max(0, d)
}
func monthStart(now int64) int64 {
	t := time.Unix(now, 0).In(p.Zone)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, p.Zone).Unix()
}
func (u *user) totals(tx *sql.Tx, now int64, r *p.Report) error {
	from := max(monthStart(now), u.created)
	skip, err := exclusions(tx, u.id, from, now)
	if err != nil {
		return err
	}
	r.Observed = measured(from, now, skip)
	r.Excluded = max(0, now-from-r.Observed)
	rows, err := tx.Query("SELECT start,end FROM incidents WHERE user=? AND (end=0 OR end>?)", u.id, from)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b int64
		if err = rows.Scan(&a, &b); err != nil {
			return err
		}
		if a >= from {
			r.Month++
		}
		if b == 0 {
			b = now
		}
		r.DownTime += measured(max(a, from), min(b, now), skip)
	}
	return rows.Err()
}

func (u *user) window(tx *sql.Tx, now, until int64, kind string) error {
	if _, err := tx.Exec("UPDATE exclusions SET end=? WHERE user=? AND (end=0 OR end>?)", now, u.id, now); err != nil {
		return err
	}
	if until == 0 || until > now {
		_, err := tx.Exec("INSERT INTO exclusions(user,kind,start,end) VALUES(?,?,?,?)", u.id, kind, now, until)
		return err
	}
	return nil
}
