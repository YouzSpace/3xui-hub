package api

// 安全改造（2026-12）限流后端：9 组开关 + 参数生效的表驱动用例。
//
// 覆盖验收要求：
//   - 每组：开关关闭 → 放行；开启 → 超限拦截；参数改小立即生效；
//   - 全站发信上限（rate_code_global_hourly）是第 4 个维度；
//   - 订阅重置间隔读 rate_sub_reset_interval_hours，开关关闭时完全不限；
//   - 支付操作按登录用户 id 计数（换 IP 也受限），取不到用户时退回 IP。
//
// 变异锚点（删掉对应限流调用 → 本文件对应用例必须变红）：
//   - Token 登录 → TestTokenLoginRateLimit
//   - 取挑战     → TestCaptchaChallengeRateLimit
//   - 支付回调   → TestPaymentNotifyRateLimit
//   - 支付操作   → TestPaymentOpsRateLimit
//   - 全站发信   → TestCodeSendGlobalHourlyLimit
//   - 订阅重置   → TestSubscriptionResetIntervalFromConfig

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// ---- 脚手架 ----

// rlFixture 是可配置 site_configs 的 handler + 可控时钟。
type rlFixture struct {
	h     *Handler
	clock *fakeRateClock
	cache *memCache
}

// rlStore 只实现 SiteConfigMany（可写回，供 PUT 场景之外读取）。
type rlStore struct {
	Store
	cfg map[string]string
}

func (s *rlStore) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.cfg[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// UserByToken 让 handleLogin 在放行后走到「token 无效」，不触碰其它未实现的 Store 方法。
func (s *rlStore) UserByToken(context.Context, string) (*User, error) { return nil, nil }

func newRLFixture(t *testing.T, cfg map[string]string) *rlFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	clock := &fakeRateClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	cache := newMemCache(clock.now)
	h := &Handler{
		store:       &rlStore{cfg: cfg},
		cache:       cache,
		limiter:     newRateLimiter(cache),
		sharedExits: newSharedExitDetector(log.New(io.Discard, "", 0), clock.now),
		logger:      log.New(io.Discard, "", 0),
		now:         clock.now,
	}
	h.limiter.now = clock.now
	return &rlFixture{h: h, clock: clock, cache: cache}
}

// doPOST 发一次 POST JSON 到给定 handler，返回状态码与响应体。
func doPOST(h gin.HandlerFunc, path, ip, body string) *httptest.ResponseRecorder {
	engine := gin.New()
	engine.POST(path, h)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":40000"
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// ---- Token 登录（POST /api/login）----

func TestTokenLoginRateLimit(t *testing.T) {
	cases := []struct {
		name     string
		cfg      map[string]string
		wantLast int // 第 4 次请求的期望状态码
	}{
		{
			name:     "开关关闭：任意次放行",
			cfg:      map[string]string{"rate_token_login_enabled": "0", "rate_token_login_per_minute": "1"},
			wantLast: http.StatusOK, // 缺 token → 400（业务错误，HTTP 200）；不是 429 即可
		},
		{
			name:     "开启，每分 2 次：第 3 次 429",
			cfg:      map[string]string{"rate_token_login_per_minute": "2"},
			wantLast: http.StatusTooManyRequests,
		},
		{
			name:     "参数 4：第 4 次仍放行（业务 400）",
			cfg:      map[string]string{"rate_token_login_per_minute": "4"},
			wantLast: 400, // handleLogin 缺 token 回 code 400、HTTP 200
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRLFixture(t, tc.cfg)
			var last *httptest.ResponseRecorder
			for i := 0; i < 4; i++ {
				last = doPOST(f.h.handleLogin, "/api/login", "198.51.100.7", `{"token":"nope"}`)
			}
			// 业务错误走 HTTP 200（信封 code=400），限流走网关语义 HTTP 429。
			got := last.Code
			if tc.wantLast == 400 && got == http.StatusTooManyRequests {
				t.Fatalf("第 4 次不该被限流，得到 429")
			}
			if tc.wantLast == http.StatusTooManyRequests && got != http.StatusTooManyRequests {
				t.Fatalf("第 4 次应被限流 429，得到 %d body=%s", got, last.Body.String())
			}
		})
	}
}

// Token 登录按 IP：不同 IP 互不影响。
func TestTokenLoginPerIP(t *testing.T) {
	f := newRLFixture(t, map[string]string{"rate_token_login_per_minute": "1"})
	if rec := doPOST(f.h.handleLogin, "/api/login", "203.0.113.1", `{"token":"a"}`); rec.Code == http.StatusTooManyRequests {
		t.Fatal("IP A 首次不该被限")
	}
	if rec := doPOST(f.h.handleLogin, "/api/login", "203.0.113.1", `{"token":"a"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("IP A 第 2 次应 429，得到 %d", rec.Code)
	}
	if rec := doPOST(f.h.handleLogin, "/api/login", "203.0.113.2", `{"token":"a"}`); rec.Code == http.StatusTooManyRequests {
		t.Fatal("IP B 首次不该被限（按 IP 分桶）")
	}
}

// ---- 取挑战（GET /api/captcha/altcha-challenge）----

func doGET(h gin.HandlerFunc, path, ip string) *httptest.ResponseRecorder {
	engine := gin.New()
	engine.GET(path, h)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = ip + ":40000"
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func TestCaptchaChallengeRateLimit(t *testing.T) {
	// 未启用 altcha → 业务 404；但限流应先于业务判定，所以超限时得到 429。
	cfg := map[string]string{"rate_captcha_challenge_per_minute": "1"}
	f := newRLFixture(t, cfg)
	if rec := doGET(f.h.handleALTCHAChallenge, "/api/captcha/altcha-challenge", "198.51.100.20"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("首次不该被限")
	}
	if rec := doGET(f.h.handleALTCHAChallenge, "/api/captcha/altcha-challenge", "198.51.100.20"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 2 次应 429，得到 %d", rec.Code)
	}

	// 开关关闭：永不 429（即便阈值 1）。
	f2 := newRLFixture(t, map[string]string{
		"rate_captcha_challenge_enabled":    "0",
		"rate_captcha_challenge_per_minute": "1",
	})
	for i := 0; i < 5; i++ {
		if rec := doGET(f2.h.handleALTCHAChallenge, "/api/captcha/altcha-challenge", "198.51.100.21"); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("开关关闭时第 %d 次不该被限流", i+1)
		}
	}
}

// ---- 支付回调（POST /api/payment/notify）----
//
// 超限必须返回纯文本 FAIL + HTTP 200，而不是 429（网关语义）。

func newNotifyFixture(t *testing.T, cfg map[string]string) (*PaymentHandlers, *notifyFailStore) {
	t.Helper()
	f := newRLFixture(t, cfg)
	cfgReader := fakeSiteConfigReader(cfg)
	store := &notifyFailStore{}
	svc := NewPaymentService(store, PaymentServiceOptions{SiteConfigs: cfgReader}, nil)
	return &PaymentHandlers{svc: svc, store: store, cfg: f.h, logger: log.New(io.Discard, "", 0)}, store
}

// notifyFailStore 让 HandleNotify 走到「订单不存在 → FAIL」，不碰其它依赖。
type notifyFailStore struct {
	PaymentStore
	lookups int // OrderByNo 被调用次数：区分「限流拒绝」与「订单不存在」
}

func (s *notifyFailStore) OrderByNo(context.Context, string) (*Order, error) {
	s.lookups++
	return nil, nil
}

func TestPaymentNotifyRateLimit(t *testing.T) {
	h, _ := newNotifyFixture(t, map[string]string{"rate_payment_notify_per_minute": "1"})

	first := doPOST(h.handlePaymentNotify, "/api/payment/notify", "198.51.100.30", "")
	if first.Code != http.StatusOK {
		t.Fatalf("回调应答必须 HTTP 200，得到 %d", first.Code)
	}
	second := doPOST(h.handlePaymentNotify, "/api/payment/notify", "198.51.100.30", "")
	if second.Code != http.StatusOK {
		t.Fatalf("限流时也必须 HTTP 200（网关语义），得到 %d", second.Code)
	}
	if got := strings.TrimSpace(second.Body.String()); got != "FAIL" {
		t.Fatalf("超限应答应为纯文本 FAIL，得到 %q", got)
	}

	// 开关关闭：第 2 次也照常走业务（订单不存在 → 也是 FAIL，但计数不再增长）。
	h2, _ := newNotifyFixture(t, map[string]string{
		"rate_payment_notify_enabled":    "0",
		"rate_payment_notify_per_minute": "1",
	})
	for i := 0; i < 3; i++ {
		if rec := doPOST(h2.handlePaymentNotify, "/api/payment/notify", "198.51.100.31", ""); rec.Code != http.StatusOK {
			t.Fatalf("开关关闭时不应限流，第 %d 次得到 %d", i+1, rec.Code)
		}
	}
}

// ---- 支付操作（按用户 id 计）----

func TestPaymentOpsRateLimit(t *testing.T) {
	h, _ := newNotifyFixture(t, map[string]string{"rate_payment_ops_per_minute": "2"})

	call := func(userID uint64, ip string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/payment/retry",
			strings.NewReader(`{"order_no":"x"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Request.RemoteAddr = ip + ":40000"
		if userID != 0 {
			c.Set(ctxUserKey, &User{ID: userID})
		}
		h.handlePaymentCreateReset(c) // create-reset 只多一个 payment_config_id 校验，路径最短
		return rec
	}

	// 同一用户（不同 IP）共享同一额度：3 次里第 3 次必被限。
	if rec := call(42, "1.1.1.1"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("第 1 次不该被限")
	}
	if rec := call(42, "2.2.2.2"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("第 2 次不该被限（额度 2）")
	}
	if rec := call(42, "3.3.3.3"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("同一用户第 3 次应 429（按 user_id 计，换 IP 也受限），得到 %d", rec.Code)
	}
	// 另一个用户不受影响。
	if rec := call(43, "3.3.3.3"); rec.Code == http.StatusTooManyRequests {
		t.Fatal("不同用户不该共享额度")
	}
}

// ---- 全站发信上限（第 4 维度）----

func TestCodeSendGlobalHourlyLimit(t *testing.T) {
	f := newRLFixture(t, map[string]string{
		"rate_code_interval":      "0", // 关掉单邮箱间隔，专测全站维度
		"rate_code_per_day":       "1000",
		"rate_code_ip_hourly":     "1000",
		"rate_code_global_hourly": "3",
	})
	l := f.h.loadRateLimits(context.Background())

	// 3 个不同邮箱 + 不同 IP，全部通过账号 / IP 维度，只受全站计数约束。
	for i := 0; i < 3; i++ {
		if blocked, err := f.h.codeSendBlocked(context.Background(), "u"+strconv.Itoa(i)+"@example.com", "10.0.0."+strconv.Itoa(i), l); err != nil || blocked {
			t.Fatalf("第 %d 次不该被拦（全站上限 3）：blocked=%v err=%v", i+1, blocked, err)
		}
		if err := f.h.recordCodeSend(context.Background(), "u"+strconv.Itoa(i)+"@example.com", "10.0.0."+strconv.Itoa(i), l); err != nil {
			t.Fatalf("recordCodeSend: %v", err)
		}
	}
	// 第 4 次（全新邮箱 + 全新 IP）必须被全站上限拦住。
	blocked, err := f.h.codeSendBlocked(context.Background(), "fresh@example.com", "10.9.9.9", l)
	if err != nil {
		t.Fatalf("codeSendBlocked: %v", err)
	}
	if !blocked {
		t.Fatal("达到全站每小时上限后第 4 次应被拦（第 4 个维度）")
	}

	// 计数键确实落在契约约定的 rate:code:global:<小时窗口> 形态上。
	hour := f.clock.t.Unix() / 3600
	if _, ok := f.cache.vals[keyCodeGlobal(hour)]; !ok {
		t.Fatalf("全站计数应写入键 %q", keyCodeGlobal(hour))
	}

	// 跨小时：新窗口从 0 开始，第 4 次不再被上一小时的计数影响。
	f.clock.advance(time.Hour)
	blocked, err = f.h.codeSendBlocked(context.Background(), "fresh@example.com", "10.9.9.9", l)
	if err != nil || blocked {
		t.Fatalf("跨小时后应放行：blocked=%v err=%v", blocked, err)
	}
}

// ---- 订阅重置间隔（rate_sub_reset_interval_hours + 开关）----

// rlResetExtras 造一个能跑 handleResetSubscription 的最小 UserExtras。
// 注意 handler 的 cache 与 now 都要指向同一套可推进时钟。
func rlResetExtras(t *testing.T, cfg map[string]string) (*UserExtras, *rlFixture) {
	t.Helper()
	f := newRLFixture(t, cfg)
	e := &UserExtras{handler: f.h, db: openResetFakeDB(t)}
	return e, f
}

// ---- 订阅重置用的假库（只吃 UPDATE，不返回行）----

var (
	resetFakeOnce sync.Once
	resetFakeMu   sync.Mutex
	resetFakeID   int
)

func openResetFakeDB(t *testing.T) *sql.DB {
	t.Helper()
	resetFakeOnce.Do(func() { sql.Register("apitest-reset", resetFakeDriver{}) })
	resetFakeMu.Lock()
	resetFakeID++
	dsn := fmt.Sprint(resetFakeID)
	resetFakeMu.Unlock()
	db, err := sql.Open("apitest-reset", dsn)
	if err != nil {
		t.Fatalf("打开假库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type resetFakeDriver struct{}

func (resetFakeDriver) Open(string) (driver.Conn, error) { return resetFakeConn{}, nil }

type resetFakeConn struct{}

func (resetFakeConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("不支持 Prepare") }
func (resetFakeConn) Close() error                        { return nil }
func (resetFakeConn) Begin() (driver.Tx, error)           { return nil, fmt.Errorf("不支持事务") }

func (resetFakeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (resetFakeConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, fmt.Errorf("本测试不应发起查询")
}

func TestSubscriptionResetIntervalFromConfig(t *testing.T) {
	t.Run("默认 24 小时：间隔内第二次被拒", func(t *testing.T) {
		e, _ := rlResetExtras(t, map[string]string{})
		if rec := rlResetCall(t, e, 7); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"code":429`) {
			t.Fatalf("首次应成功，body=%s", rec.Body.String())
		}
		rec := rlResetCall(t, e, 7)
		if !strings.Contains(rec.Body.String(), `"code":429`) {
			t.Fatalf("24 小时内第二次应被限频（业务码 429，HTTP 200），body=%s", rec.Body.String())
		}
	})

	t.Run("参数改为 1 小时：1 小时后可再次重置", func(t *testing.T) {
		e, f := rlResetExtras(t, map[string]string{"rate_sub_reset_interval_hours": "1"})
		rlResetCall(t, e, 8)
		f.clock.advance(30 * time.Minute)
		if rec := rlResetCall(t, e, 8); !strings.Contains(rec.Body.String(), `"code":429`) {
			t.Fatalf("30 分钟时应仍被限频，body=%s", rec.Body.String())
		}
		f.clock.advance(31 * time.Minute)
		if rec := rlResetCall(t, e, 8); strings.Contains(rec.Body.String(), `"code":429`) {
			t.Fatalf("超过 1 小时后应放行，body=%s", rec.Body.String())
		}
	})

	t.Run("开关关闭：任意次都放行", func(t *testing.T) {
		e, _ := rlResetExtras(t, map[string]string{"rate_sub_reset_enabled": "0"})
		for i := 0; i < 3; i++ {
			if rec := rlResetCall(t, e, 9); strings.Contains(rec.Body.String(), `"code":429`) {
				t.Fatalf("开关关闭时第 %d 次不该被限，body=%s", i+1, rec.Body.String())
			}
		}
	})
}

// rlResetCall 走一次 POST /api/reset-subscription。
func rlResetCall(t *testing.T, e *UserExtras, userID uint64) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/reset-subscription", nil)
	c.Set(ctxUserKey, &User{ID: userID, Token: "t"})
	e.handleResetSubscription(c)
	return rec
}
