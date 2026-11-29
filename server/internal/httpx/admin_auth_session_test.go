package httpx

// 安全审计 6.5 的接线测试：证明 AdminAuth 真的在看 IP/UA，而不只是数据存进去了。
//
// 为什么必须走真实路由：如果只测 SessionStore.Set/Get，删掉 AdminAuth 里那段比对
// 代码测试也照样绿 —— 那就证明不了「接线」存在。

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/config"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
)

// adminSessionTestDB 建一个只含 admins 表的最小库，用完 DROP。
// MySQL 不可用时 Skip（CI 无库不应判失败）。
func adminSessionTestDB(t *testing.T, caseName string) *sql.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("REGION04_MYSQL_DSN"))
	if dsn == "" {
		dsn = "root:@tcp(127.0.0.1:3306)/?timeout=3s"
	}
	admin, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Skipf("MySQL 不可用: %v", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("MySQL 不可用: %v", err)
	}
	schema := fmt.Sprintf("ch_admsess_%s_%d", caseName, os.Getpid())
	_, _ = admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "`"); err != nil {
		admin.Close()
		t.Fatalf("建库失败: %v", err)
	}
	admin.Close()

	db, err := sql.Open("mysql", strings.Replace(dsn, "/?", "/"+schema+"?", 1))
	if err != nil {
		t.Fatalf("连测试库失败: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE admins (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		username varchar(64) NOT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`); err != nil {
		t.Fatalf("建 admins 表失败: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO admins (id, username) VALUES (1, 'zoe')`); err != nil {
		t.Fatalf("插入管理员失败: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		if a, err := sql.Open("mysql", dsn); err == nil {
			_, _ = a.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
			a.Close()
		}
	})
	return db
}

type sessionTestRig struct {
	app *App
	r   *gin.Engine
}

func newSessionRig(t *testing.T, lifetime time.Duration) *sessionTestRig {
	t.Helper()
	db := adminSessionTestDB(t, "ua")
	cfg := &config.Config{Session: config.SessionConfig{Lifetime: lifetime}}
	app := NewApp(db, cfg)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/login", func(c *gin.Context) {
		app.SetAdminSession(c, 1)
		c.JSON(http.StatusOK, gin.H{"code": 0})
	})
	r.GET("/admin-api/probe", app.AdminAuth(nil), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "ok"})
	})
	return &sessionTestRig{app: app, r: r}
}

func (rig *sessionTestRig) login(t *testing.T, ua, ip string) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/login", nil)
	req.Header.Set("User-Agent", ua)
	req.RemoteAddr = ip + ":12345"
	rig.r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("登录失败: status=%d", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == AdminSessionCookie {
			return c
		}
	}
	t.Fatal("登录没有下发会话 cookie")
	return nil
}

func (rig *sessionTestRig) probe(cookie *http.Cookie, ua, ip string) int {
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/admin-api/probe", nil)
	req.Header.Set("User-Agent", ua)
	req.RemoteAddr = ip + ":12345"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rig.r.ServeHTTP(w, req)
	return w.Code
}

// UA 完全变化 = 换了客户端：必须 401 且会话作废（不能只是拒绝本次）。
func TestAdminAuthKicksOnUAChange(t *testing.T) {
	rig := newSessionRig(t, 2*time.Hour)
	cookie := rig.login(t, "UA-Edge-Android", "203.0.113.9")

	if got := rig.probe(cookie, "UA-Edge-Android", "203.0.113.9"); got != http.StatusOK {
		t.Fatalf("同设备同 IP 应放行，实际 %d", got)
	}
	if got := rig.probe(cookie, "UA-Chrome-Desktop", "203.0.113.9"); got != http.StatusUnauthorized {
		t.Fatalf("UA 变化必须 401，实际 %d", got)
	}
	// 会话必须已被删除：换回原 UA 也不能再用
	if got := rig.probe(cookie, "UA-Edge-Android", "203.0.113.9"); got != http.StatusUnauthorized {
		t.Fatalf("UA 变化后会话应作废，换回原 UA 也须 401，实际 %d", got)
	}
}

// IP 变化只记日志，不拒绝 —— 手机漫游 / 多出口切换太常见。
func TestAdminAuthAllowsIPChange(t *testing.T) {
	rig := newSessionRig(t, 2*time.Hour)
	cookie := rig.login(t, "UA-Edge-Android", "203.0.113.9")

	if got := rig.probe(cookie, "UA-Edge-Android", "198.51.100.7"); got != http.StatusOK {
		t.Fatalf("IP 变化应放行（只记日志），实际 %d", got)
	}
}

// 没有 cookie / 伪造 cookie 必须是 401（且是真实 HTTP 401，不是 200+body 401）。
func TestAdminAuthRejectsMissingSession(t *testing.T) {
	rig := newSessionRig(t, 2*time.Hour)
	if got := rig.probe(nil, "UA-any", "203.0.113.9"); got != http.StatusUnauthorized {
		t.Fatalf("无 cookie 必须 HTTP 401，实际 %d", got)
	}
	bogus := &http.Cookie{Name: AdminSessionCookie, Value: "deadbeef"}
	if got := rig.probe(bogus, "UA-any", "203.0.113.9"); got != http.StatusUnauthorized {
		t.Fatalf("伪造 cookie 必须 HTTP 401，实际 %d", got)
	}
}

// 会话硬过期：超过 lifetime 后即使 UA/IP 都没变也必须重新登录。
func TestAdminAuthExpiresSession(t *testing.T) {
	rig := newSessionRig(t, time.Millisecond)
	cookie := rig.login(t, "UA-A", "203.0.113.9")
	time.Sleep(5 * time.Millisecond)
	if got := rig.probe(cookie, "UA-A", "203.0.113.9"); got != http.StatusUnauthorized {
		t.Fatalf("过期会话必须 HTTP 401，实际 %d", got)
	}
	// 过期后 store 里也不该留着
	if n := rig.app.session.Len(); n != 0 {
		t.Fatalf("过期会话应被删除，当前仍有 %d 条", n)
	}
}
