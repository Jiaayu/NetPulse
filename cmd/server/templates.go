package main

import (
	"fmt"
	p "github.com/Jiaayu/NetPulse/internal/protocol"
	"strings"
	"time"
)

func heading(kind, name, text string) string {
	icon := "🔵"
	switch kind {
	case "offline":
		icon = "🔴"
	case "reminder", "unstable", "service":
		icon = "🟠"
	case "brief":
		icon = "🟡"
	case "recovery", "stable", "register", "rebind":
		icon = "🟢"
	}
	return icon + " " + strings.TrimSpace(name) + " · " + text
}

func moment(t int64) string { return time.Unix(t, 0).In(p.Zone).Format("01月02日 15:04:05") }
func length(d int64) string {
	if d >= 3600 && d%3600 == 0 {
		return fmt.Sprintf("%d 小时", d/3600)
	}
	if d >= 3600 && d%60 == 0 {
		return fmt.Sprintf("%d 小时 %d 分钟", d/3600, d/60%60)
	}
	if d >= 60 && d%60 == 0 {
		return fmt.Sprintf("%d 分钟", d/60)
	}
	return p.Duration(d)
}

func recoveryText(start, end int64, n int, brief bool) (string, string, string) {
	kind, title := "recovery", "已恢复"
	if brief {
		kind, title = "brief", "已恢复"
		if end-start <= 300 {
			title = "短暂中断，已恢复"
		}
	}
	duration := length(end - start)
	title += " · 约 " + duration
	body := fmt.Sprintf("断网时间（估计）  %s\n恢复时间  %s\n本次约中断 %s，今天共断网 %d 次。", moment(start), moment(end), duration, n)
	return kind, title, body
}

func preview(body string) string {
	lines := strings.Split(body, "\n")
	if len(lines) > 1 {
		lines = lines[:2]
	}
	return strings.Join(lines, "  ·  ")
}
