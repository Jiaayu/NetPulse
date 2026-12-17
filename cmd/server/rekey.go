package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
)

// bind serializes key changes with registrations, without blocking heartbeats.
// Only switch destinations after the new Max account accepts the notification.
func (s *server) rekey(w http.ResponseWriter, r *http.Request, token string) {
	var body struct{ Key, PushURL string }
	if json.NewDecoder(r.Body).Decode(&body) != nil || !maxKey.MatchString(body.Key) {
		reply(w, 400, nil)
		return
	}
	if !matchesAddress(body.Key, body.PushURL) {
		reply(w, 422, nil)
		return
	}
	var id, name string
	err := s.db.QueryRow("SELECT id,name FROM users WHERE auth=? AND mode='active'", mac(s.db.secret, "auth/"+token)).Scan(&id, &name)
	if errors.Is(err, sql.ErrNoRows) {
		reply(w, 401, nil)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	hash := mac(s.db.secret, "key/"+body.Key)
	var owner string
	err = s.db.QueryRow("SELECT user FROM sendkeys WHERE hash=?", hash).Scan(&owner)
	if err == nil {
		if owner == id {
			reply(w, 204, nil)
		} else {
			reply(w, 409, nil)
		}
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, err)
		return
	}
	if err = s.immediate(notice{uid: id, name: name, event: newEvent(), kind: "rekey", title: name + "通知已接入 Server酱 Max"}, body.Key, "今后的断网和恢复提醒将发送到这里。"); err != nil {
		log.Printf("Max 推送未确认: %v", err)
		reply(w, 502, nil)
		return
	}
	encrypted := s.db.cipher.Seal(nil, nil, []byte(body.Key), []byte(id))
	err = s.db.transaction(func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM outbox WHERE user=?", id); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE sendkeys SET hash=? WHERE user=?", hash, id); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE users SET encrypted=? WHERE id=?", encrypted, id)
		return err
	})
	if err != nil {
		fail(w, err)
		return
	}
	log.Println("Max 换绑通知已受理")
	reply(w, 204, nil)
}
