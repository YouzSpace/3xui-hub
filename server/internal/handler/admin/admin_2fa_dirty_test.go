package admin

// 2FA 开关开着但密钥缺失/为空时的登录行为：
// 绝不能静默跳过二次验证，必须拒绝并提示管理员重置。

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestLoginRejects2FAEnabledWithoutSecret(t *testing.T) {
	cases := []struct {
		name   string
		secret sql.NullString
	}{
		{"NULL 密钥", sql.NullString{Valid: false}},
		{"空字符串密钥", sql.NullString{String: "", Valid: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			clock := &fakeClock{t: time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
			hash, err := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
			if err != nil {
				t.Fatalf("bcrypt: %v", err)
			}
			h := &AdminAuthRoutes{
				app:  httpx.NewApp(nil, nil),
				now:  clock.now,
				auth: newLoginGuard(5, 900*time.Second, clock.now),
			}
			h.lookupAdmin = func(_ context.Context, username string) (*adminCredentials, error) {
				return &adminCredentials{
					ID: 1, Username: username, PasswordHash: string(hash),
					Google2FAEnabled: true,
					Google2FASecret:  tc.secret,
				}, nil
			}

			code, body := postLogin(t, h, "203.0.113.51", "admin", "pw", "")
			if code != http.StatusUnauthorized || decodeLogin(t, body).Code != 401 {
				t.Fatalf("2FA 配置异常应拒绝登录（401），实际 HTTP %d: %s", code, body)
			}
			if got := decodeLogin(t, body).Msg; got != "二次验证配置异常，请管理员重置" {
				t.Fatalf("应提示配置异常，实际: %s", got)
			}
		})
	}
}
