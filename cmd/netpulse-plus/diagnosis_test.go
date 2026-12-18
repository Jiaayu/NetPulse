package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	p "github.com/Jiaayu/NetPulse/internal/protocol"
)

func sample(at int64, bad ...string) reading {
	r := reading{At: at, Uptime: at, Probes: map[string]probe{}, CloudState: "在线"}
	for _, k := range []string{"网关 ICMP", "主路由管理页", "Mesh 1", "DNS", "外网 HTTPS", "IP 直连", "云端查询", "电脑"} {
		r.Probes[k] = probe{up, 10}
	}
	for _, k := range bad {
		r.Probes[k] = probe{down, 0}
	}
	return r
}

func TestClassifyAndRecover(t *testing.T) {
	for _, tc := range []struct {
		bad   []string
		title string
		n     int
	}{
		{[]string{"电脑", "IP 直连", "网关 ICMP"}, "", 4},
		{[]string{"Mesh 1"}, "", 1},
		{[]string{"Mesh 1"}, "Mesh 节点未响应", 2},
		{[]string{"主路由管理页", "网关 ICMP", "外网 HTTPS"}, "主路由或上联异常", 2},
		{[]string{"DNS", "外网 HTTPS"}, "疑似 DNS 故障", 2},
		{[]string{"DNS", "外网 HTTPS", "IP 直连"}, "外网请求异常", 2},
		{[]string{"云端查询"}, "", 2},
		{[]string{"云端查询"}, "云端状态查询异常", 3},
	} {
		var tr tracker
		at := int64(300)
		for range tc.n {
			if tr.step(sample(at, tc.bad...), p.Report{}) != nil {
				t.Fatal("premature recovery")
			}
			at += p.Interval
		}
		if tr.step(sample(at), p.Report{}) != nil {
			t.Fatal("need two successful samples")
		}
		a := tr.step(sample(at+p.Interval), p.Report{})
		if tc.title == "" {
			if a != nil {
				t.Errorf("spurious incident %v", tc.bad)
			}
			continue
		}
		if a == nil {
			t.Fatalf("missing %s", tc.title)
		}
		title, _ := a.classification()
		if title != tc.title || a.End != at || a.Start != 300 {
			t.Errorf("%s: %+v", title, a)
		}
	}
}

func TestInterruptedSamples(t *testing.T) {
	var tr tracker
	for i, fail := range []bool{true, false, true, false, false} {
		r := sample(300 + int64(i)*30)
		if fail {
			r.Probes["DNS"] = probe{State: down}
		}
		if a := tr.step(r, p.Report{}); a != nil {
			t.Fatal("nonconsecutive failures counted")
		}
	}
	tr.step(sample(500, "Mesh 1"), p.Report{})
	tr.step(sample(530, "Mesh 1"), p.Report{})
	for _, ts := range []int64{560, 590} {
		r := sample(ts)
		r.Probes["Mesh 1"] = probe{State: unknown}
		if tr.step(r, p.Report{}) != nil {
			t.Fatal("unknown is not a recovery")
		}
	}
	tr.step(sample(620), p.Report{})
	if a := tr.step(sample(650), p.Report{}); a == nil || a.Issues["Mesh 1"].Back != 620 {
		t.Fatal("missing recovery")
	}
}

func TestFirmwareGapAndHeartbeat(t *testing.T) {
	var tr tracker
	r := sample(300)
	r.Firmware = "2.0.1"
	tr.step(r, p.Report{})
	tr.step(sample(330, "主路由管理页", "外网 HTTPS"), p.Report{})
	tr.step(sample(360, "外网 HTTPS"), p.Report{})
	r = sample(390)
	r.Firmware = "2.0.2"
	tr.step(r, p.Report{})
	a := tr.step(sample(420), p.Report{Recent: []p.Incident{{Start: 315, End: 390}}})
	if a == nil {
		t.Fatal("no event")
	}
	title, body := a.message()
	if !strings.Contains(title, "疑似路由器升级") || !strings.Contains(body, "2.0.2") || a.Heart.Start != 315 {
		t.Fatal(title, body)
	}
	r = sample(600)
	r.Uptime = 10
	tr.step(r, p.Report{})
	if a = tr.step(sample(630), p.Report{}); a == nil || !a.Gap || !a.Reboot {
		t.Fatal("host restart not detected")
	}
}

func memoryStore(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return db
}
func put(t *testing.T, db *sql.DB, r reading, rep p.Report) {
	t.Helper()
	if err := record(db, r, rep, true); err != nil {
		t.Fatal(err)
	}
}
func scalar(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	var s string
	if err := db.QueryRow(q).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
func TestDurableRecovery(t *testing.T) {
	db := memoryStore(t)
	for _, ts := range []int64{100, 130} {
		put(t, db, sample(ts, "DNS"), p.Report{})
	}
	rep := p.Report{Recent: []p.Incident{{Start: 100, End: 160}}}
	for _, ts := range []int64{160, 190, 190, 220} {
		put(t, db, sample(ts), rep)
	}
	if scalar(t, db, "SELECT count(*) FROM reports") != "1" || scalar(t, db, "SELECT delivery FROM reports") != "pending" {
		t.Fatal("lost or duplicated report")
	}
	n := 0
	send := func(_ context.Context, _ string, _ analysis) string {
		n++
		if n == 1 {
			return "pending"
		}
		return "unknown"
	}
	for _, ts := range []int64{220, 235, 250, 280, 340, 500} {
		if err := deliver(context.Background(), db, sample(ts), "test", send); err != nil {
			t.Fatal(err)
		}
	}
	if n != 2 || scalar(t, db, "SELECT delivery FROM reports") != "unknown" {
		t.Fatal("unexpected resend")
	}
	put(t, db, sample(32*86400), p.Report{})
	if scalar(t, db, "SELECT count(*) FROM samples") != "1" || scalar(t, db, "SELECT count(*) FROM reports") != "0" {
		t.Fatal("retention")
	}
}

func TestRecoveredHeartbeatOnly(t *testing.T) {
	db := memoryStore(t)
	rep := p.Report{Recent: []p.Incident{{Start: 120, End: 240}, {Start: 10, End: 70}}}
	for _, ts := range []int64{100, 130, 160, 190, 220, 250} {
		put(t, db, sample(ts), p.Report{})
	}
	for _, ts := range []int64{280, 310} {
		put(t, db, sample(ts), rep)
	}
	var out strings.Builder
	if err := history(db, &out, false, 0); err != nil {
		t.Fatal(err)
	}
	if scalar(t, db, "SELECT count(*) FROM reports") != "1" || !strings.Contains(out.String(), "云端心跳中断") {
		t.Fatal(out.String())
	}
}

func TestReplayBoundaries(t *testing.T) {
	db := memoryStore(t)
	for _, at := range []int64{150, 180, 210, 3750, 3780} {
		put(t, db, sample(at), p.Report{})
	}
	var out strings.Builder
	if err := history(db, &out, true, 180); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if strings.Count(s, "云端状态") != 3 || !strings.HasPrefix(s, p.Date(180)) || !strings.Contains(s, p.Date(3750)) {
		t.Error("expected chronological, half-open one hour window")
	}
}
func TestMaintenanceSurvivesCloudFailure(t *testing.T) {
	db := memoryStore(t)
	r := sample(100)
	r.PauseUntil = 210
	r.CloudState = "维护中"
	put(t, db, r, p.Report{})
	for _, ts := range []int64{130, 160, 190} {
		put(t, db, sample(ts, "云端查询", "外网 HTTPS"), p.Report{})
	}
	for _, ts := range []int64{220, 250} {
		put(t, db, sample(ts), p.Report{})
	}
	if scalar(t, db, "SELECT delivery FROM reports") != "muted" {
		t.Fatal("maintenance not respected")
	}
}
