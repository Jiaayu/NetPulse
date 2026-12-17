// Package protocol contains the on-wire types shared by the two binaries.
package protocol

import (
	"fmt"
	"time"
)

const (
	Interval  = 30
	Threshold = 95
)

var Zone = time.FixedZone("UTC+8", 8*3600)

func Date(t int64) string { return time.Unix(t, 0).In(Zone).Format("2006-01-02 15:04:05") }
func Duration(t int64) string {
	if t >= 3600 {
		return fmt.Sprintf("%d小时%d分%d秒", t/3600, t/60%60, t%60)
	}
	if t >= 60 {
		return fmt.Sprintf("%d分%d秒", t/60, t%60)
	}
	return fmt.Sprintf("%d秒", t)
}

type Registration struct{ Key, Name, Binding, PushURL string }
type Session struct{ Token string }
type Pause struct{ Seconds int64 }
type Incident struct{ Start, End int64 }
type Report struct {
	Excluded                                         int64
	Reminders                                        bool
	Name, State                                      string
	Now, Last, PauseUntil, Since, Observed, DownTime int64
	Today, Month, Pending, Failed                    int
	Recent                                           []Incident
}

func Show(r Report, history bool) {
	fmt.Printf("%s  %s  %s（北京时间）\n", r.Name, r.State, Date(r.Now))
	if history {
		if len(r.Recent) == 0 {
			fmt.Println("尚无断网记录")
		}
		for _, e := range r.Recent {
			end, d := "尚未恢复", r.Now-e.Start
			if e.End > 0 {
				end, d = Date(e.End), e.End-e.Start
			}
			fmt.Printf("断网约 %s  →  %s  约 %s\n", Date(e.Start), end, Duration(d))
		}
		return
	}
	if r.PauseUntil > 0 {
		fmt.Println("维护至", Date(r.PauseUntil))
	}
	if r.State == "离线" {
		fmt.Println("断网时间（估计）", Date(r.Since))
	} else {
		fmt.Println("最近连接", Date(r.Last))
	}
	fmt.Printf("今日断网 %d 次，本月 %d 次，累计约 %s", r.Today, r.Month, Duration(r.DownTime))
	if r.Observed > 0 {
		fmt.Printf("，本月观测期间在线率 %.3f%%", 100*(1-float64(r.DownTime)/float64(r.Observed)))
	}
	if r.Excluded > 0 {
		fmt.Printf("，已排除 %s", Duration(r.Excluded))
	}
	reminder := "关闭"
	if r.Reminders {
		reminder = "开启"
	}
	fmt.Printf("\n通知待发 %d 条，失败记录 %d 条，持续提醒%s\n", r.Pending, r.Failed, reminder)
}
