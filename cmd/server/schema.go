package main

import (
	"database/sql"
	"errors"
)

const version = "1.1.0"

func (s *store) migrate() error {
	return s.transaction(func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		if v == 11 {
			return nil
		}
		if v != 0 {
			return errors.New("不支持的数据库版本")
		}
		_, err := tx.Exec(`
ALTER TABLE users ADD COLUMN mode TEXT NOT NULL DEFAULT 'active';
ALTER TABLE users ADD COLUMN reminders INTEGER NOT NULL DEFAULT 1;
ALTER TABLE users ADD COLUMN next_alert INTEGER NOT NULL DEFAULT 0;
UPDATE users SET next_alert=down+1800 WHERE down>0;
ALTER TABLE outbox ADD COLUMN event TEXT NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN kind TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE outbox ADD COLUMN incident INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN sending INTEGER NOT NULL DEFAULT 0;
UPDATE outbox SET event=lower(hex(randomblob(12)));
CREATE UNIQUE INDEX outbox_event ON outbox(event);
CREATE TABLE deliveries (
 id INTEGER PRIMARY KEY AUTOINCREMENT, user TEXT NOT NULL, name TEXT NOT NULL,
 event TEXT NOT NULL, kind TEXT NOT NULL, title TEXT NOT NULL, at INTEGER NOT NULL,
 outcome TEXT NOT NULL, provider TEXT NOT NULL, elapsed INTEGER NOT NULL, detail TEXT NOT NULL
);
CREATE INDEX delivery_time ON deliveries(at);
CREATE INDEX delivery_user ON deliveries(user,at);
CREATE TABLE exclusions (
 id INTEGER PRIMARY KEY, user TEXT NOT NULL, kind TEXT NOT NULL,
 start INTEGER NOT NULL, end INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX exclusions_user ON exclusions(user,start);
CREATE UNIQUE INDEX one_server_gap ON exclusions(kind) WHERE user='' AND end=0;
INSERT INTO exclusions(user,kind,start,end)
 SELECT id,'maintenance',unixepoch(),paused FROM users WHERE paused>unixepoch();
CREATE TABLE service (id INTEGER PRIMARY KEY CHECK(id=1), seen INTEGER NOT NULL, baseline INTEGER NOT NULL, fault INTEGER NOT NULL);
INSERT INTO service VALUES(1,0,0,0);
PRAGMA user_version=11;`)
		return err
	})
}
