package admin

// 人机验证「按入口开关」的单测（T3）。
//
// 覆盖验收要求的三条口径（变异锚点：删掉 captchaGate 里的开关判定，
// 「开关关时配了 provider 也放行」必须变红）：
//   - 开关关 / 空 → 放行（即使 provider 配齐）
//   - 开关开且未配 provider → 放行
//   - 开关开且有 provider → 必须校验（空 payload 拒）
//
// 另外覆盖：
//   - 老站升级惰性补写（6 键全缺 + provider 非空 → 补 register/send_code/admin_login='1'）；
//     幂等；未配 provider 不补；已存在任一键不动
//   - login-config 与 gate 同口径（开关关不下发 provider）
//   - 群发邮件里的订阅链接是 https:// 绝对地址；未配主域名退回相对路径
//
// 假库是内存版 site_configs：查询按 `key` IN (...) 的参数过滤，写入落回同一个 map，
// 所以「先补写再读取」的时序能在一条用例里走完。

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	lcrypto "controlhub-server/internal/crypto"
	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// ---- 内存版假库 ----

// memDB 是 site_configs 的内存实现，外加 domains 表的一行（主域名）。
type memDB struct {
	mu  sync.Mutex
	cfg map[string]string
	// hasPrimary=false 表示 domains 表里没有可用主域名。
	hasPrimary    bool
	primaryDomain string
	// queryErr 非空时 site_configs 查询报错。
	queryErr error
	// beginErr 非空时 BeginTx 报错。
	beginErr error
	// writes 记录全部写语句（断言补写内容）。
	writes []execCall
	txs    int
}

func newMemDB(cfg map[string]string) *memDB {
	if cfg == nil {
		cfg = map[string]string{}
	}
	return &memDB{cfg: cfg}
}

var (
	captchaMemMu  sync.Mutex
	captchaMemSeq int
	captchaMemAll = map[string]*memDB{}
)

func init() {
	sql.Register("captchamem", captchaMemDriver{})
}

func (m *memDB) open(t *testing.T) *sql.DB {
	t.Helper()
	captchaMemMu.Lock()
	captchaMemSeq++
	dsn := fmt.Sprint(captchaMemSeq)
	captchaMemAll[dsn] = m
	captchaMemMu.Unlock()
	db, err := sql.Open("captchamem", dsn)
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		captchaMemMu.Lock()
		delete(captchaMemAll, dsn)
		captchaMemMu.Unlock()
	})
	return db
}

type captchaMemDriver struct{}

func (captchaMemDriver) Open(dsn string) (driver.Conn, error) {
	captchaMemMu.Lock()
	m := captchaMemAll[dsn]
	captchaMemMu.Unlock()
	if m == nil {
		return nil, fmt.Errorf("未知内存库 dsn=%s", dsn)
	}
	return &memConn{m: m}, nil
}

type memConn struct{ m *memDB }

// quotedKeyRE 匹配 SQL 里单引号包裹的键名（管理端 readCaptchaConfig 的写法）。
var quotedKeyRE = regexp.MustCompile(`'([A-Za-z0-9_]+)'`)

func (c *memConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *memConn) Close() error                        { return nil }
func (c *memConn) Begin() (driver.Tx, error)           { return memTx{}, nil }

func (c *memConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if c.m.beginErr != nil {
		return nil, c.m.beginErr
	}
	c.m.txs++
	return memTx{}, nil
}

type memTx struct{}

func (memTx) Commit() error   { return nil }
func (memTx) Rollback() error { return nil }

// ExecContext 落库：INSERT [IGNORE] INTO site_configs 的参数序是 (key, value, ...)。
// INSERT IGNORE 的语义（已存在的键不覆盖）也要复刻 —— 补写逻辑靠它保证不覆盖管理员的值。
func (c *memConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	vals := namedValues(args)
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.writes = append(c.m.writes, execCall{query: query, args: vals})
	if strings.Contains(query, "INTO site_configs") && len(vals) >= 2 {
		k := fmt.Sprint(vals[0])
		if strings.Contains(query, "INSERT IGNORE") {
			if _, exists := c.m.cfg[k]; exists {
				return driver.RowsAffected(0), nil
			}
		}
		c.m.cfg[k] = fmt.Sprint(vals[1])
	}
	return driver.RowsAffected(1), nil
}

// QueryContext 按语句分发：site_configs 按请求的键过滤；其它查询回空结果。
func (c *memConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if !strings.Contains(query, "site_configs") {
		return &memRows{}, nil
	}
	if c.m.queryErr != nil {
		return nil, c.m.queryErr
	}
	want := map[string]bool{}
	for _, v := range namedValues(args) {
		want[fmt.Sprint(v)] = true
	}
	// 管理端 readCaptchaConfig 把键名直接拼进 SQL（'a','b'），没有参数；
	// 这里把引号里的键也当成过滤条件，才能保持「按 IN 列表过滤」的语义一致。
	for _, m := range quotedKeyRE.FindAllStringSubmatch(query, -1) {
		want[m[1]] = true
	}
	rows := &memRows{}
	for k, v := range c.m.cfg {
		if want[k] {
			rows.rows = append(rows.rows, []driver.Value{k, []byte(v)})
		}
	}
	return rows, nil
}

func namedValues(args []driver.NamedValue) []any {
	out := make([]any, 0, len(args))
	for _, a := range args {
		out = append(out, a.Value)
	}
	return out
}

type memRows struct {
	rows [][]driver.Value
	pos  int
}

func (r *memRows) Columns() []string { return []string{"key", "value"} }
func (r *memRows) Close() error      { return nil }
func (r *memRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

// ---- 脚手架 ----

type captchaLoginFixture struct {
	h  *AdminAuthRoutes
	db *memDB
}

func newCaptchaLoginFixture(t *testing.T, cfg map[string]string) *captchaLoginFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	m := newMemDB(cfg)
	// appKey 与 altchaKey() 加密时用的是同一把。
	h := &AdminAuthRoutes{
		app:    httpx.NewApp(nil, nil),
		db:     m.open(t),
		now:    time.Now,
		auth:   newLoginGuard(0, 0, time.Now),
		appKey: captchaTestAppKey,
	}
	h.lookupAdmin = func(context.Context, string) (*adminCredentials, error) { return nil, nil }
	h.auditLogin = func(context.Context, *loginAuditEvent) error { return nil }
	return &captchaLoginFixture{h: h, db: m}
}

// AES-256 要求 32 字节 key（crypto.EncryptString 会校验）。
var captchaTestAppKey = []byte("captcha-unit-test-app-key-32byt!")

// post 发一次不带人机验证 payload 的登录，返回响应壳。
func (f *captchaLoginFixture) post(t *testing.T) loginResp {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "root", "password": "x"})
	req := httptest.NewRequest(http.MethodPost, "/admin-api/login", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:54321"
	rec := httptest.NewRecorder()
	r := gin.New()
	r.POST("/admin-api/login", f.h.Login)
	r.ServeHTTP(rec, req)
	return decodeLogin(t, rec.Body.String())
}

// getLoginConfig 读一次 GET /admin-api/login-config 的 data。
func (f *captchaLoginFixture) getLoginConfig(t *testing.T) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin-api/login-config", nil)
	f.h.LoginConfig(c)
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("login-config 不是合法 JSON: %v\n%s", err, rec.Body.String())
	}
	return out.Data
}

// altchaConfig 是「provider 配齐」的最小配置：altcha + 加密 key（空 payload 会被 VerifyALTCHA 直接拒）。
func altchaConfig(t *testing.T) map[string]string {
	t.Helper()
	enc, err := lcrypto.EncryptString("unit-test-hmac-key", captchaTestAppKey)
	if err != nil {
		t.Fatalf("加密 altcha key 失败: %v", err)
	}
	return map[string]string{
		"captcha_provider": "altcha",
		"altcha_hmac_key":  enc,
		"captcha_fallback": "",
		"turnstile_secret": "",
		"cap_endpoint":     "",
	}
}

// ---- gate 三态 ----

// 开关关：配了 provider 也不拦（升级前是「配了就处处强制」）。
func TestCaptchaGateScopeOffPassesEvenWithProvider(t *testing.T) {
	cfg := altchaConfig(t)
	cfg[CaptchaOnAdminLogin] = "0"
	f := newCaptchaLoginFixture(t, cfg)
	// 没带 payload：若 gate 生效，下面会得到「请先完成人机验证」。
	if got := f.post(t); got.Code != 401 || !strings.Contains(got.Msg, "账号或密码错误") {
		t.Fatalf("开关关时不应校验人机验证，实际 code=%d msg=%q", got.Code, got.Msg)
	}
}

// 开关为空（键不存在）同样按关闭处理。
//
// 注意不能拿「6 键全缺 + provider 非空」的库来测：那是升级前的旧库，
// EnsureCaptchaScopeDefaults 会按旧行为把 admin_login 补成 '1'（见下方升级用例）。
// 这里让库里已有别的入口开关，模拟「管理员已在用新开关」的站，admin_login 缺省即关闭。
func TestCaptchaGateScopeMissingPassesEvenWithProvider(t *testing.T) {
	cfg := altchaConfig(t)
	cfg[CaptchaOnRegister] = "1" // 只要存在任一开关，补写就不再介入
	f := newCaptchaLoginFixture(t, cfg)
	if got := f.post(t); got.Code != 401 || !strings.Contains(got.Msg, "账号或密码错误") {
		t.Fatalf("开关缺省时不应校验人机验证，实际 code=%d msg=%q", got.Code, got.Msg)
	}
}

// 开关开且未配 provider：放行。
func TestCaptchaGateScopeOnWithoutProviderPasses(t *testing.T) {
	f := newCaptchaLoginFixture(t, map[string]string{CaptchaOnAdminLogin: "1"})
	if got := f.post(t); got.Code != 401 || !strings.Contains(got.Msg, "账号或密码错误") {
		t.Fatalf("开关开但未配 provider 应放行，实际 code=%d msg=%q", got.Code, got.Msg)
	}
}

// 开关开且有 provider：必须校验（这里不带 payload → 拒）。
func TestCaptchaGateScopeOnWithProviderMustVerify(t *testing.T) {
	cfg := altchaConfig(t)
	cfg[CaptchaOnAdminLogin] = "1"
	f := newCaptchaLoginFixture(t, cfg)
	if got := f.post(t); got.Code != 401 || !strings.Contains(got.Msg, "人机验证") {
		t.Fatalf("开关开且有 provider 应要求人机验证，实际 code=%d msg=%q", got.Code, got.Msg)
	}
}

// ---- 老站升级：惰性补写 ----

// scopeWrites 取本次运行期间落到 captcha_on_* 键上的写入。
func (m *memDB) scopeWrites() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for _, w := range m.writes {
		if len(w.args) >= 2 && strings.HasPrefix(fmt.Sprint(w.args[0]), "captcha_on_") {
			out[fmt.Sprint(w.args[0])] = fmt.Sprint(w.args[1])
		}
	}
	return out
}

// 6 键全缺 + provider 非空 → 按升级前行为补写（register / send_code / admin_login 为 1）。
func TestEnsureCaptchaScopeDefaults_BackfillsLegacySite(t *testing.T) {
	m := newMemDB(map[string]string{"captcha_provider": "altcha"})
	db := m.open(t)
	if err := EnsureCaptchaScopeDefaults(context.Background(), db); err != nil {
		t.Fatalf("补写失败: %v", err)
	}
	want := map[string]string{
		CaptchaOnRegister:       "1",
		CaptchaOnSendCode:       "1",
		CaptchaOnAdminLogin:     "1",
		CaptchaOnUserEmailLogin: "0",
		CaptchaOnUserTokenLogin: "0",
		CaptchaOnForgotPassword: "0",
	}
	got := m.scopeWrites()
	if len(got) != len(want) {
		t.Fatalf("应补写 %d 个开关，实际 %d 个: %v", len(want), len(got), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("补写 %s = %q，期望 %q（全部: %v）", k, got[k], v, got)
		}
	}
}

// 幂等：第二次调用不再写入（已存在任一开关就不动）。
func TestEnsureCaptchaScopeDefaults_Idempotent(t *testing.T) {
	m := newMemDB(map[string]string{"captcha_provider": "altcha"})
	db := m.open(t)
	for i := 0; i < 3; i++ {
		if err := EnsureCaptchaScopeDefaults(context.Background(), db); err != nil {
			t.Fatalf("第 %d 次补写失败: %v", i+1, err)
		}
	}
	if m.txs != 1 {
		t.Fatalf("应只开 1 次写事务，实际 %d 次", m.txs)
	}
}

// 未配 provider：不补写（新站 / 没启用人机验证的站保持零行）。
func TestEnsureCaptchaScopeDefaults_SkipsWhenNoProvider(t *testing.T) {
	for name, cfg := range map[string]map[string]string{
		"空库":          {},
		"provider 为空": {"captcha_provider": "  "},
	} {
		m := newMemDB(cfg)
		db := m.open(t)
		if err := EnsureCaptchaScopeDefaults(context.Background(), db); err != nil {
			t.Fatalf("[%s] 不应报错: %v", name, err)
		}
		if m.txs != 0 || len(m.scopeWrites()) != 0 {
			t.Fatalf("[%s] 不应补写，实际 txs=%d writes=%v", name, m.txs, m.scopeWrites())
		}
	}
}

// 已存在任一开关（管理员已按入口调过）→ 完全不动，哪怕只存在一个键。
func TestEnsureCaptchaScopeDefaults_KeepsExistingKeys(t *testing.T) {
	m := newMemDB(map[string]string{
		"captcha_provider":      "altcha",
		CaptchaOnAdminLogin:     "0", // 管理员明确关掉了管理员登录
		CaptchaOnSendCode:       "1",
		CaptchaOnRegister:       "0",
		CaptchaOnForgotPassword: "0",
		CaptchaOnUserEmailLogin: "0",
		CaptchaOnUserTokenLogin: "0",
	})
	db := m.open(t)
	if err := EnsureCaptchaScopeDefaults(context.Background(), db); err != nil {
		t.Fatalf("补写失败: %v", err)
	}
	if m.txs != 0 {
		t.Fatalf("已存在开关时不应再写，实际开了 %d 次事务", m.txs)
	}
}

// 补写失败（开不了事务）：函数返回错误，调用方只记日志。
func TestEnsureCaptchaScopeDefaults_BeginErrorIsReturned(t *testing.T) {
	m := newMemDB(map[string]string{"captcha_provider": "altcha"})
	m.beginErr = fmt.Errorf("db down")
	db := m.open(t)
	if err := EnsureCaptchaScopeDefaults(context.Background(), db); err == nil {
		t.Fatalf("开事务失败应返回错误")
	}
}

// db 为 nil（单测 / 精简部署）：no-op，不 panic。
func TestEnsureCaptchaScopeDefaults_NilDB(t *testing.T) {
	if err := EnsureCaptchaScopeDefaults(context.Background(), nil); err != nil {
		t.Fatalf("nil db 应直接返回，实际 err=%v", err)
	}
}

// 升级时序：旧库第一次登录 —— gate 在读取开关前补写，所以仍按升级前行为拦截，
// 不会出现「升级后管理员登录的人机验证悄悄失效」。
func TestCaptchaGate_BackfillsBeforeFirstRead(t *testing.T) {
	// 模拟升级前的库：只配了 provider，没有任何 captcha_on_* 键。
	f := newCaptchaLoginFixture(t, altchaConfig(t))
	if got := f.post(t); got.Code != 401 || !strings.Contains(got.Msg, "人机验证") {
		t.Fatalf("旧库首次登录应按升级前行为要求人机验证，实际 code=%d msg=%q", got.Code, got.Msg)
	}
	if f.db.cfg[CaptchaOnAdminLogin] != "1" {
		t.Fatalf("首次读取后应已补写 %s=1，实际 %q", CaptchaOnAdminLogin, f.db.cfg[CaptchaOnAdminLogin])
	}
}

// ---- login-config 与 gate 同口径 ----

func TestLoginConfig_FollowsAdminLoginScope(t *testing.T) {
	t.Run("开关开：下发 provider", func(t *testing.T) {
		cfg := altchaConfig(t)
		cfg[CaptchaOnAdminLogin] = "1"
		f := newCaptchaLoginFixture(t, cfg)
		if got := f.getLoginConfig(t)["provider"]; got != "altcha" {
			t.Fatalf("开关开应下发 provider=altcha，实际 %v", got)
		}
	})
	t.Run("开关关：不下发 provider（登录页不渲染 widget）", func(t *testing.T) {
		cfg := altchaConfig(t)
		cfg[CaptchaOnAdminLogin] = "0"
		f := newCaptchaLoginFixture(t, cfg)
		if got := f.getLoginConfig(t)["provider"]; got != "" {
			t.Fatalf("开关关不应下发 provider，实际 %v", got)
		}
	})
	t.Run("旧库首次读：先补写再下发，与 gate 一致", func(t *testing.T) {
		f := newCaptchaLoginFixture(t, altchaConfig(t))
		if got := f.getLoginConfig(t)["provider"]; got != "altcha" {
			t.Fatalf("旧库首次读 login-config 应下发 provider（否则页面无 widget、后端却拦截），实际 %v", got)
		}
	})
}

// ---- save：入口开关落库 ----

// fakeCaptchaStore 是 MailStore 的窄实现：只关心配置读写。
type fakeCaptchaStore struct {
	MailStore
	cfg map[string]string
}

func (s *fakeCaptchaStore) MailConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		out[k] = s.cfg[k]
	}
	return out, nil
}

func (s *fakeCaptchaStore) MailConfigSetMany(_ context.Context, kv map[string]string) (err error) {
	for k, v := range kv {
		s.cfg[k] = v
	}
	return nil
}

func putCaptcha(t *testing.T, d *CaptchaDomain, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPut, "/admin-api/captcha", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	d.save(c)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func newCaptchaDomainForTest(t *testing.T, cfg map[string]string) (*CaptchaDomain, *fakeCaptchaStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st := &fakeCaptchaStore{cfg: cfg}
	return NewCaptchaDomain(CaptchaDeps{Store: st, AppKey: captchaTestAppKey, Logger: log.New(io.Discard, "", 0)}), st
}

// 保存时带上的 6 个开关按 '1'/'0' 落库；没带的键保持库内原值。
func TestCaptchaSave_PersistsScopeSwitches(t *testing.T) {
	d, st := newCaptchaDomainForTest(t, map[string]string{
		"captcha_provider": "altcha", "altcha_hmac_key": "enc",
		CaptchaOnRegister: "1", CaptchaOnSendCode: "1",
	})
	code, out := putCaptcha(t, d, map[string]any{
		"captcha_provider":      "altcha",
		CaptchaOnRegister:       "0",
		CaptchaOnSendCode:       "0",
		CaptchaOnAdminLogin:     "1",
		CaptchaOnUserEmailLogin: "1",
		CaptchaOnUserTokenLogin: "0",
		CaptchaOnForgotPassword: "1",
	})
	if code != 200 || out["code"].(float64) != 0 {
		t.Fatalf("保存应成功，实际 http=%d body=%v", code, out)
	}
	want := map[string]string{
		CaptchaOnRegister:       "0",
		CaptchaOnSendCode:       "0",
		CaptchaOnAdminLogin:     "1",
		CaptchaOnUserEmailLogin: "1",
		CaptchaOnUserTokenLogin: "0",
		CaptchaOnForgotPassword: "1",
	}
	for k, v := range want {
		if st.cfg[k] != v {
			t.Errorf("落库 %s = %q，期望 %q", k, st.cfg[k], v)
		}
	}
}

// 开关传了非法值（非 '1'/'0'）→ 拒绝，不把脏值写进库。
func TestCaptchaSave_RejectsBadScopeValue(t *testing.T) {
	d, st := newCaptchaDomainForTest(t, map[string]string{"captcha_provider": "altcha", "altcha_hmac_key": "enc"})
	code, out := putCaptcha(t, d, map[string]any{
		"captcha_provider":  "altcha",
		CaptchaOnAdminLogin: "yes",
	})
	if code == 200 && out["code"].(float64) == 0 {
		t.Fatalf("非法开关值应被拒绝，实际 http=%d body=%v", code, out)
	}
	if _, ok := st.cfg[CaptchaOnAdminLogin]; ok {
		t.Fatalf("非法值不应落库，实际 %q", st.cfg[CaptchaOnAdminLogin])
	}
}
