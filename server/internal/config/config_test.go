package config

import (
	"testing"

	"github.com/go-sql-driver/mysql"
)

// DSN 必须把「数据存储时区」和「MySQL 会话时区」都钉死为 UTC：
//   - loc=UTC / parseTime=true：驱动把库里的字面量打上 UTC 标签；
//   - time_zone='+00:00'：驱动每次建连执行 SET，覆盖 MySQL 跟随主机系统时区的默认行为，
//     否则 TIMESTAMP 列在非 UTC 主机上会整体偏移（2026-12-02 迁机实测 8 小时）。
func TestDSNSessionTimezoneIsUTC(t *testing.T) {
	cfg := DBConfig{
		Host: "127.0.0.1", Port: "3306", Database: "controlhub",
		Username: "root", Password: "p@ss:w/ord",
	}
	dsn := cfg.DSN()

	// 裸字符串里应是 URL 编码后的 "'+00:00'"
	if want := "time_zone=%27%2B00%3A00%27"; !containsStr(dsn, want) {
		t.Fatalf("DSN 缺少 %q：%s", want, dsn)
	}

	// 驱动解析后，Params["time_zone"] 恰好是 "'+00:00'"，并且 loc 是 UTC、parseTime 打开。
	mc, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("ParseDSN 失败（密码含特殊字符也要能解析）：%v\nDSN=%s", err, dsn)
	}
	if got := mc.Params["time_zone"]; got != "'+00:00'" {
		t.Fatalf("time_zone 参数 = %q，期望 %q", got, "'+00:00'")
	}
	if mc.Loc == nil || mc.Loc.String() != "UTC" {
		t.Fatalf("loc 期望 UTC，实际 %v", mc.Loc)
	}
	if !mc.ParseTime {
		t.Fatalf("parseTime 必须开启")
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
