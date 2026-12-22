// Command netpulse-plus collects local evidence alongside an existing heartbeat.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

const usage = "用法 netpulse-plus [-state 客户端目录] [-from '年-月-日 时:分'] check | run | samples | history | set-key"

func run(ctx context.Context, dir, action, from string, in io.Reader, out io.Writer) error {
	var start int64
	if from != "" {
		ts, err := time.ParseInLocation("2006-01-02 15:04", from, p.Zone)
		if err != nil || ts.Unix() <= 0 || action != "samples" {
			return errors.New("-from 仅适用于 samples，按北京时间输入，例如 2025-01-01 03:00")
		}
		start = ts.Unix()
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("请检查客户端目录及权限（700）")
	}
	switch action {
	case "history", "samples":
		db, err := openStore(dir, false)
		if err != nil {
			return err
		}
		defer db.Close()
		return history(db, out, action == "samples", start)
	case "set-key":
		return saveKey(dir, in)
	case "run", "check":
	default:
		return errors.New(usage)
	}
	c, err := readConfig(filepath.Join(dir, "plus.json"))
	if err != nil {
		return err
	}
	s, err := readSession(dir)
	if err != nil {
		return err
	}
	if action == "check" {
		r, _ := collect(ctx, c, s)
		printSample(out, r)
		return nil
	}
	var key string
	if c.Notify {
		key, err = readKey(dir)
		if err != nil {
			return err
		}
	}
	db, err := openStore(dir, true)
	if err != nil {
		return err
	}
	defer db.Close()
	ticker := time.NewTicker(p.Interval * time.Second)
	defer ticker.Stop()
	for {
		r, report := collect(ctx, c, s)
		if ctx.Err() != nil {
			return nil
		}
		if err = record(db, r, report, c.Notify); err != nil {
			return err
		}
		if err = deliver(ctx, db, r, key, postMax); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func main() {
	dir := flag.String("state", "/var/lib/netpulse", "client directory")
	from := flag.String("from", "", "回放从指定北京时间开始的一小时采样")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(ctx, *dir, flag.Arg(0), *from, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
