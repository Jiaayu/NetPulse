package main

import (
	"fmt"
	"sort"
	"strings"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

type failure struct {
	First, Last, Back int64
	Samples           int
}

type analysis struct {
	Start, End, Settled           int64
	Before, After                 string
	Issues                        map[string]failure
	Heart                         p.Incident
	Gap, Reboot, Muted            bool
	IPWorked, GatewayWorked, PCUp bool
	Confirmed                     bool
	Bad, Good                     int
}

type tracker struct {
	At, Uptime, VersionAt, PauseUntil int64
	Version                           string
	Open                              *analysis
}

func (a analysis) failed(name string) bool { return a.Issues[name].Samples > 0 }
func (a analysis) classification() (string, string) {
	admin, web, dns := a.failed("主路由管理页"), a.failed("外网 HTTPS"), a.failed("DNS")
	switch {
	case a.Reboot:
		return "采集主机曾重启", "采样中断前后系统启动时间改变，缺口内无法判断其他设备状态。"
	case (web || admin) && a.Before != "" && a.After != "" && a.Before != a.After:
		return "疑似路由器升级重启", "中断前后固件由 " + a.Before + " 变为 " + a.After + "，请结合路由器日志确认。"
	case admin && web && !a.GatewayWorked:
		return "主路由或上联异常", "管理页与外网均有失败，请检查网关、交换机及供电记录。"
	case web && dns && a.IPWorked:
		return "疑似 DNS 故障", "域名和网页检测均有失败，同时仍能通过 IP 连接。"
	case web:
		return "外网请求异常", "HTTPS 检测失败，请核对上联和检测站点。单凭这一项无法确定运营商责任。"
	case admin:
		return "主路由管理页异常", "请检查管理服务、地址和本地链路。"
	case dns:
		return "域名解析异常", "DNS 查询有失败记录，请核对解析服务。"
	}
	for name := range a.Issues {
		if strings.HasPrefix(name, "Mesh ") {
			return "Mesh 节点未响应", "请检查节点地址、回程和供电。ICMP 超时也可能由网络策略引起。"
		}
	}
	switch {
	case a.Gap:
		return "本地采样中断", "采样不连续，无法确认中间的宽带状态。"
	case a.failed("监控服务"):
		return "云端监控中断", "服务端报告监控中断，请核对云端服务。"
	case a.Heart.Start > 0 || a.failed("心跳"):
		return "云端心跳中断", "本地外网检测未发现对应故障，请核对心跳进程和云端链路。"
	default:
		return "云端状态查询异常", "状态查询和心跳分开传输，请检查查询接口、凭据和服务端。"
	}
}

func (a analysis) message() (string, string) {
	title, why := a.classification()
	rows := []string{p.Date(a.Start) + " 至 " + p.Date(a.End) + "（北京时间）", why}
	if a.Gap && !a.Reboot {
		rows = append(rows, "本次有采样缺口，部分时段状态未知。")
	}
	if a.Heart.End > a.Heart.Start {
		rows = append(rows, fmt.Sprintf("云端心跳中断约 %s，%s 至 %s", p.Duration(a.Heart.End-a.Heart.Start), p.Date(a.Heart.Start), p.Date(a.Heart.End)))
	}
	var names []string
	for name := range a.Issues {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f := a.Issues[name]
		line := fmt.Sprintf("%s　%s 首次异常，%d 次", name, p.Date(f.First), f.Samples)
		if f.Back > 0 {
			line += "，" + p.Date(f.Back) + " 恢复"
		}
		rows = append(rows, line)
	}
	if a.PCUp {
		rows = append(rows, "电脑在观测期间有响应。")
	}
	return "网络诊断 · " + title, strings.Join(rows, "\n")
}

// A failed ICMP or TCP reference probe alone cannot establish a home outage.
// A service interruption and a failed query are distinct from a lost heartbeat.
func (r reading) signals() map[string]probe {
	out := map[string]probe{}
	for k, v := range r.Probes {
		if k != "网关 ICMP" && k != "IP 直连" && k != "电脑" {
			out[k] = v
		}
	}
	if out["云端查询"].State == up {
		switch r.CloudState {
		case "离线":
			out["心跳"] = probe{State: down}
		case "监控中断":
			out["监控服务"] = probe{State: down}
		case "在线", "维护中":
			out["心跳"] = probe{State: up}
			out["监控服务"] = probe{State: up}
		}
	}
	return out
}

func (t *tracker) step(r reading, report p.Report) *analysis {
	if r.At <= t.At {
		return nil
	}
	gap := t.At > 0 && r.At-t.At > p.Threshold
	signals := r.signals()
	bad, queryOnly := false, true
	for name, v := range signals {
		if v.State == down {
			bad = true
			queryOnly = queryOnly && name == "云端查询"
		}
	}
	if r.Probes["云端查询"].State == up {
		// Remember a maintenance period across a failed status call.
		if r.PauseUntil > r.At {
			t.PauseUntil = r.PauseUntil
		}
	}
	if t.Open == nil && (bad || gap) {
		a := &analysis{Start: r.At, Issues: map[string]failure{}}
		if gap {
			a.Start = t.At + p.Interval
		}
		if t.At-t.VersionAt <= 300 {
			a.Before = t.Version
		}
		t.Open = a
	}
	reboot := gap && r.Uptime > 0 && t.Uptime > 0 && r.At-r.Uptime > t.At-t.Uptime+90
	t.At, t.Uptime = r.At, r.Uptime
	if r.Firmware != "" {
		t.Version, t.VersionAt = r.Firmware, r.At
	}
	a := t.Open
	if a == nil {
		if r.Probes["云端查询"].State == up && r.PauseUntil == 0 {
			t.PauseUntil = 0
		}
		return nil
	}
	a.Muted = a.Muted || t.PauseUntil >= a.Start || r.CloudState == "维护中"
	a.Gap = a.Gap || gap
	a.Reboot = a.Reboot || reboot
	if r.Firmware != "" {
		a.After = r.Firmware
	}
	if r.Probes["外网 HTTPS"].State == down {
		a.IPWorked = a.IPWorked || r.Probes["IP 直连"].State == up
		a.GatewayWorked = a.GatewayWorked || r.Probes["网关 ICMP"].State == up
	}
	a.PCUp = a.PCUp || r.Probes["电脑"].State == up
	for k, v := range signals {
		f := a.Issues[k]
		if v.State == down {
			if f.First == 0 {
				f.First = r.At
			}
			f.Last, f.Back = r.At, 0
			f.Samples++
		} else if v.State == up && f.Samples > 0 && f.Back == 0 {
			f.Back = r.At
		}
		if f.Samples > 0 {
			a.Issues[k] = f
		}
	}
	for _, i := range report.Recent {
		if i.Start >= a.Start-p.Threshold && i.Start <= r.At && (i.End == 0 || i.End >= a.Start-p.Interval) {
			a.Heart = i
			break
		}
	}
	if bad {
		a.Good = 0
		a.Bad++
		if a.Bad >= 3 || a.Bad >= 2 && !queryOnly {
			a.Confirmed = true
		}
		return nil
	}
	a.Bad = 0
	// Missing evidence is not recovery, including a previously failed Mesh ping.
	healthy := true
	for _, name := range []string{"主路由管理页", "DNS", "外网 HTTPS", "云端查询"} {
		healthy = healthy && signals[name].State == up
	}
	for name, f := range a.Issues {
		if f.Back == 0 && signals[name].State != up {
			healthy = false
		}
	}
	if !healthy {
		a.Good = 0
		return nil
	}
	if a.Good == 0 {
		a.End = r.At
	}
	a.Good++
	if a.Good < 2 {
		return nil
	}
	t.Open = nil
	if r.PauseUntil == 0 {
		t.PauseUntil = 0
	}
	if !a.Confirmed && !a.Gap && a.Heart.End == 0 {
		return nil
	}
	a.Settled = r.At
	return a
}
