package trafficday

import (
	"os"
	"strings"
	"time"
)

const (
	// DefaultLocationName 与流量同步历史口径保持一致。
	DefaultLocationName = "Asia/Shanghai"
	// WindowDays 是用户端流量详情固定展示的自然日数量。
	WindowDays = 30
)

// Location 读取 PANEL_BUSINESS_TIMEZONE；未配置或非法时回落到北京时间以外的历史兼容值 UTC。
func Location() *time.Location {
	name := strings.TrimSpace(os.Getenv("PANEL_BUSINESS_TIMEZONE"))
	if name == "" {
		name = DefaultLocationName
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Date 返回时刻在业务时区下的自然日。
func Date(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02")
}

// Window 返回截至 now 所在业务日的连续 days 个自然日，起止均包含。
// 返回值中的日期字符串按时间升序排列，末项恒为业务时区的“今天”。
func Window(now time.Time, loc *time.Location, days int) (from, to string, dates []string) {
	if loc == nil {
		loc = time.UTC
	}
	if days < 1 {
		days = 1
	}
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	dates = make([]string, 0, days)
	for offset := days - 1; offset >= 0; offset-- {
		dates = append(dates, today.AddDate(0, 0, -offset).Format("2006-01-02"))
	}
	return dates[0], dates[len(dates)-1], dates
}

// RetentionCutoff 返回保留 days 个自然日时的删除边界：严格早于该日期的行应删除。
// 例如保留 30 天、今天为 12 月 30 日，则边界是 12 月 1 日。
func RetentionCutoff(now time.Time, loc *time.Location, days int) string {
	if loc == nil {
		loc = time.UTC
	}
	if days < 1 {
		return ""
	}
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	return today.AddDate(0, 0, -(days - 1)).Format("2006-01-02")
}
