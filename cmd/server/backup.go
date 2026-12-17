package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

const magic = "NetPulse-Backup-1\n"

func backupCommand(dir string, args []string) error {
	root := os.Getenv("NETPULSE_BACKUP_DIR")
	if root == "" {
		root = "/var/backups/netpulse"
	}
	keyPath := os.Getenv("NETPULSE_BACKUP_KEY")
	if keyPath == "" {
		keyPath = "/etc/netpulse/backup.key"
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	if len(key) != 32 {
		return errors.New("备份密钥应为 32 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return err
	}
	if args[0] == "backup" && len(args) == 1 {
		return backup(dir, root, aead, time.Now().In(p.Zone))
	}
	if len(args) != 2 {
		return errors.New("用法 backup | verify 备份文件 | -state 新目录 restore 备份文件")
	}
	sealed, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	if args[0] == "restore" {
		if err = os.Mkdir(dir, 0700); err != nil {
			return fmt.Errorf("需要不存在的新目录: %w", err)
		}
		if err = unpack(dir, sealed, aead); err != nil {
			return err
		}
		fmt.Println("已恢复并验证", dir)
		return nil
	}
	temp, err := os.MkdirTemp("", "netpulse-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	return unpack(temp, sealed, aead)
}

func checkDB(db *sql.DB, master []byte) error {
	var check, match string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("数据库完整性检查失败")
	}
	var bad int
	if err := db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&bad); err != nil {
		return err
	}
	if bad != 0 {
		return errors.New("外键检查失败")
	}
	if err := db.QueryRow("SELECT checksum FROM meta LIMIT 1").Scan(&match); err != nil {
		return err
	}
	if mac(master, "database") != match {
		return errors.New("主密钥与数据库不匹配")
	}
	return nil
}

func unpack(dir string, sealed []byte, aead cipher.AEAD) error {
	if !bytes.HasPrefix(sealed, []byte(magic)) {
		return errors.New("备份格式不正确")
	}
	data, err := aead.Open(nil, nil, sealed[len(magic):], []byte(magic))
	if err != nil || len(data) <= 32 {
		return errors.New("备份校验失败")
	}
	path := filepath.Join(dir, "monitor.db")
	if err = os.WriteFile(path, data[32:], 0600); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	if err = checkDB(db, data[:32]); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "master.key"), data[:32], 0600); err != nil {
		return err
	}
	fmt.Println("数据库、外键和主密钥校验通过")
	return nil
}

func putFile(root, name string, data []byte) error {
	f, err := os.CreateTemp(root, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(root, name))
}

func keep(root, pattern string, n int) error {
	names, err := filepath.Glob(filepath.Join(root, pattern))
	if err != nil {
		return err
	}
	sort.Strings(names)
	for len(names) > n {
		if err = os.Remove(names[0]); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}

func backup(dir, root string, aead cipher.AEAD, now time.Time) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "netpulse-snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	master, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		return err
	}
	if len(master) != 32 {
		return errors.New("主密钥无效")
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "monitor.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	if err = checkDB(db, master); err != nil {
		return err
	}
	path := filepath.Join(tmp, "snapshot.db")
	if _, err = db.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sealed := aead.Seal([]byte(magic), nil, append(master, raw...), []byte(magic))
	if err = unpack(tmp, sealed, aead); err != nil {
		return err
	}
	day := "day-" + now.Format("2006-01-02") + ".npb"
	year, week := now.ISOWeek()
	weekly := fmt.Sprintf("week-%04d-%02d.npb", year, week)
	if err = putFile(root, day, sealed); err != nil {
		return err
	}
	if _, e := os.Stat(filepath.Join(root, weekly)); errors.Is(e, os.ErrNotExist) {
		if err = putFile(root, weekly, sealed); err != nil {
			return err
		}
	} else if e != nil {
		return e
	}
	if err = keep(root, "day-????-??-??.npb", 7); err != nil {
		return err
	}
	if err = keep(root, "week-????-??.npb", 4); err != nil {
		return err
	}
	fmt.Println("加密备份已写入", day)
	return nil
}
