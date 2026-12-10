package admin

// rate_limit_domain.go 是限流配置的读写 API（Issue #187 限流参数减负）。
//
//	GET /admin-api/rate-limits   返回 4 个 rate_* 键，缺失补默认值，值为字符串
//	PUT /admin-api/rate-limits   逐键校验后写 site_configs，返回保存后的全量
//
// Issue #187：42 个散参数收敛为 4 个。旧键不在本 API 暴露（设置页隐藏），但后端
// 各处仍按旧键读取兜底（库里的历史值继续生效）；全局限流只剩
// rate_ip_per_minute 一个数值管全局（60 秒窗口计数，判「IP 发得太频繁」）。
//
// 保存后推进进程内配置版本号（httpx.BumpRateConfigVersion），让管理端登录 guard
// 与全局限流的 60 秒缓存立即失效 —— 改完立即生效，不用等缓存过期、更不用重启。
//
// 校验规则：
//   - 参数：整数 1 ~ 1000000（0 不允许 —— 这些参数没有「不限」的合理场景，
//     要放行整站限流用下方的开关口径或删掉值回退默认）；
//   - 未知键忽略（不报错，允许旧前端多传）；
//   - 已知键的非法值整单拒绝（400），避免把错值写进库。

import (
	"context"
	"strconv"
	"strings"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// rateLimitKeys 是对外暴露的 8 个键（Issue #187：42 → 8，顺序即 GET 输出顺序）。
//
// 全部按**分钟 / 次**计数，没有任何「每秒」量纲（用户口径 2026-12-10）。
var rateLimitKeys = []string{
	// 全站防护：每 IP 每分钟总请求数（唯一的全局数值，覆盖一切未列明的路径）
	"rate_ip_per_minute",
	// 扫描防护：每 IP 每分钟允许的 404 次数，超过即封禁
	"rate_probe_per_minute",
	// 扫描防护：首次封禁时长（分钟）
	"rate_probe_ban_minutes",
	// 全站防护：超速封禁（第 1、2 次封几分钟；第 3 次起封几小时）
	"rate_ban_minutes",
	"rate_ban_hours",
	// 登录防护：连续失败锁定（既有语义不动）
	"rate_login_max_attempts",
	"rate_login_lock_seconds",
	// 注册防护：同 IP 每小时注册数（既有语义不动）
	"rate_register_ip_hourly",
}

// rateLimitDefaults 是缺失配置时的回填值。
//
// 每分钟类参数一律落在 8 ~ 100（用户口径 2026-12-10）：
//   - rate_ip_per_minute 默认 60（每分钟总请求数；8 是地板，100 是天花板）
//   - rate_probe_per_minute 默认 8（每分钟 404 次数上限，取地板值）
//
// 封禁时长（用户口径：保留宽容，防误封）：
//   - rate_probe_ban_minutes 默认 10（404 探测首次封禁 10 分钟，重犯翻倍，封顶 24h）
//   - rate_ban_minutes 默认 5（全局超速第 1、2 次各封 5 分钟）
//   - rate_ban_hours 默认 24（全局超速第 3 次起封 24 小时）
//
// 其余 3 项与 internal/handler/api/ratelimit.go 的 defaultRate* 常量同值。
var rateLimitDefaults = map[string]string{
	"rate_ip_per_minute":      "60",
	"rate_probe_per_minute":   "8",
	"rate_probe_ban_minutes":  "10",
	"rate_ban_minutes":        "5",
	"rate_ban_hours":          "24",
	"rate_login_max_attempts": "5",
	"rate_login_lock_seconds": "300",
	"rate_register_ip_hourly": "10",
}

// maxRateLimitValue 是参数上限（契约 1.5：1 ~ 1000000）。
const maxRateLimitValue = 1000000

// 每分钟类参数的**代码默认值**区间（用户口径 2026-12-10）：
// 默认值只能落在 8 ~ 100 之间（AI 改代码时不许写 3，也不许写 300）。
//
// 注意：这不是用户配置的区间。用户在后台可以配任意 1 ~ 1000000 的值 ——
// 那是用户的决定，代码不替他钳制，也不拒绝保存。
const (
	minRateDefaultPerMinute = 8
	maxRateDefaultPerMinute = 100
)

// perMinuteKeys 是按「每分钟次数」语义、默认值受 8~100 约束的键。
var perMinuteKeys = map[string]bool{
	"rate_ip_per_minute":    true,
	"rate_probe_per_minute": true,
}

// RateLimitStore 是本域对 site_configs 的最小读写依赖。
// 生产用 admin.NewSQLStore(db)（同时实现 SiteConfigMany / SiteConfigSetMany）。
type RateLimitStore interface {
	SiteConfigMany(ctx context.Context, keys []string) (map[string]string, error)
	SiteConfigSetMany(ctx context.Context, kv []KV) error
}

// RateLimitDomain 是限流配置的 HTTP 入口。
type RateLimitDomain struct {
	store RateLimitStore
}

// NewRateLimitDomain 构造。Store 为空直接 panic：配置读写不能静默降级。
func NewRateLimitDomain(store RateLimitStore) *RateLimitDomain {
	if store == nil {
		panic("admin: RateLimitStore 不能为空")
	}
	return &RateLimitDomain{store: store}
}

// Register 挂路由（挂在 adminGroup 上，自动带鉴权）。
func (d *RateLimitDomain) Register(r gin.IRouter) {
	r.GET("/rate-limits", d.show)
	r.PUT("/rate-limits", d.save)
}

// show 读 4 个键并补默认值。
func (d *RateLimitDomain) show(c *gin.Context) {
	values, err := d.store.SiteConfigMany(ctxOf(c), rateLimitKeys)
	if err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "读取限流配置失败", "data", nil)), 500)
		return
	}
	out := &jsObj{}
	for _, k := range rateLimitKeys {
		v := values[k]
		if v == "" {
			v = rateLimitDefaults[k]
		}
		out.put(k, v)
	}
	writeJSON(c, phpEncode(jo("code", 0, "msg", "ok", "data", out)))
}

// save 逐键校验后写入 site_configs，返回保存后的全量。
func (d *RateLimitDomain) save(c *gin.Context) {
	payload := jsonInput(c)

	kv := make([]KV, 0, len(payload))
	for _, k := range rateLimitKeys {
		raw, present := payload[k]
		if !present || raw == nil {
			continue
		}
		value, ok, msg := validateRateLimitValue(k, raw)
		if !ok {
			writeJSONStatus(c, phpEncode(jo("code", 400, "msg", msg, "data", nil)), 400)
			return
		}
		v := value
		kv = append(kv, KV{Key: k, Value: &v})
	}

	// 未知键忽略（不报错、不写入）—— 允许前端多传；旧键由后端各处读取兜底。

	if err := d.store.SiteConfigSetMany(ctxOf(c), kv); err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "保存限流配置失败", "data", nil)), 500)
		return
	}

	// 立即失效管理端登录 guard 与全局限流的 60 秒缓存。
	httpx.BumpRateConfigVersion()

	// 回读全量：写入与回读之间若被并发改写，以库里的值为准。
	d.show(c)
}

// validateRateLimitValue 校验单个键。返回 (规范化的字符串值, 是否合法, 错误提示)。
func validateRateLimitValue(key string, raw any) (string, bool, string) {
	s, ok := rateLimitRawString(raw)
	if !ok {
		return "", false, key + " 的值非法"
	}
	s = strings.TrimSpace(s)

	// 参数键：整数 1 ~ 1000000（用户可自由配置，不受默认值区间约束）。
	n, err := strconv.Atoi(s)
	if err != nil {
		return "", false, key + " 必须是整数"
	}
	if n < 1 || n > maxRateLimitValue {
		return "", false, key + " 必须在 1 ~ " + strconv.Itoa(maxRateLimitValue) + " 之间"
	}
	return strconv.Itoa(n), true, ""
}

// rateLimitRawString 把 JSON 值转成字符串（接受字符串与数字字面量）。
func rateLimitRawString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case jsonNumber:
		return string(t), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	}
	return "", false
}
