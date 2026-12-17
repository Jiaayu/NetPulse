package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Keep the wrapping key out of SQLite. Refuse to silently change it on restart.
func loadSecret(dir string) ([]byte, error) {
	path := filepath.Join(dir, "master.key")
	secret, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Stat(filepath.Join(dir, "monitor.db")); !errors.Is(e, os.ErrNotExist) {
			return nil, errors.New("monitor.db exists but master.key is missing")
		}
		secret = make([]byte, 32)
		if _, err = rand.Read(secret); err != nil {
			return nil, err
		}
		file, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return nil, e
		}
		_, err = file.Write(secret)
		if e = file.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return nil, err
	}
	if len(secret) != 32 {
		return nil, errors.New("invalid master.key")
	}
	return secret, nil
}

func mac(secret []byte, value string) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

type store struct {
	*sql.DB
	secret []byte
	cipher cipher.AEAD
}

func openStore(dir string) (*store, error) {
	secret, err := loadSecret(dir)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "monitor.db")+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 PRAGMA busy_timeout=5000;
 PRAGMA journal_mode=WAL;
 PRAGMA synchronous=FULL;
 PRAGMA foreign_keys=ON;
 CREATE TABLE IF NOT EXISTS meta(checksum TEXT PRIMARY KEY);
 CREATE TABLE IF NOT EXISTS users(
 id TEXT PRIMARY KEY, binding TEXT NOT NULL, auth TEXT NOT NULL UNIQUE,
 encrypted BLOB NOT NULL, name TEXT NOT NULL, created INTEGER NOT NULL,
 last INTEGER NOT NULL, paused INTEGER NOT NULL DEFAULT 0,
 down INTEGER NOT NULL DEFAULT 0, unstable INTEGER NOT NULL DEFAULT 0,
 since INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS sendkeys(
 hash TEXT PRIMARY KEY, user TEXT NOT NULL UNIQUE REFERENCES users(id));
 -- Before key rotation was supported, the user ID was the key hash.
 INSERT INTO sendkeys(hash,user) SELECT id,id FROM users
 WHERE NOT EXISTS(SELECT 1 FROM sendkeys WHERE user=users.id);
 CREATE TABLE IF NOT EXISTS incidents(
 user TEXT NOT NULL REFERENCES users(id), start INTEGER NOT NULL,
 end INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user,start));
 CREATE UNIQUE INDEX IF NOT EXISTS one_active ON incidents(user) WHERE end=0;
 CREATE TABLE IF NOT EXISTS outbox(
 seq INTEGER PRIMARY KEY, user TEXT NOT NULL REFERENCES users(id),
 title TEXT NOT NULL, body TEXT NOT NULL,
 tries INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS queue_order ON outbox(user,seq);
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	check := mac(secret, "database")
	var saved string
	err = db.QueryRow("SELECT checksum FROM meta LIMIT 1").Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = db.Exec("INSERT INTO meta VALUES(?)", check)
	} else if err == nil && check != saved {
		err = errors.New("wrong master.key")
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &store{db, secret, box}
	if err = s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

type user struct {
	mode                                         string
	reminders                                    bool
	nextAlert                                    int64
	id, name                                     string
	created, last, paused, down, unstable, since int64
}

const fields = "id,name,created,last,paused,down,unstable,since,mode,reminders,next_alert"

func (u *user) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&u.id, &u.name, &u.created, &u.last, &u.paused, &u.down, &u.unstable, &u.since, &u.mode, &u.reminders, &u.nextAlert)
}
func (s *store) transaction(f func(*sql.Tx) error) error {
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = f(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *store) authorized(token string, f func(*sql.Tx, *user) error) error {
	return s.transaction(func(tx *sql.Tx) error {
		var u user
		err := u.scan(tx.QueryRow("SELECT "+fields+" FROM users WHERE mode='active' AND auth=?", mac(s.secret, "auth/"+token)))
		if err != nil {
			return err
		}
		return f(tx, &u)
	})
}
func (u *user) save(tx *sql.Tx) error {
	_, err := tx.Exec("UPDATE users SET last=?, paused=?, down=?, unstable=?, since=?,reminders=?,next_alert=? WHERE id=?", u.last, u.paused, u.down, u.unstable, u.since, u.reminders, u.nextAlert, u.id)
	return err
}
func (u *user) notify(tx *sql.Tx, kind string, start int64, title, body string) error {
	_, err := tx.Exec("INSERT INTO outbox(user,title,body,event,kind,incident) VALUES(?,?,?,?,?,?)", u.id, heading(kind, u.name, title), body, newEvent(), kind, start)
	return err
}
