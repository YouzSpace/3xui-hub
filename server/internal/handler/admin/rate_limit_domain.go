package admin

// rate_limit_domain.go 是限流配置的读写 API（安全改造 2026-12，契约 1.5）。
//
//	GET /admin-api/rate-limits   返回全部 rate_* 键（开关 + 参数），缺失补默认值，值为字符串
//	PUT /admin-api/rate-limits   逐键校验后写 site_configs，返回保存后的全量
//
// 保存后推进进程内配置版本号（httpx.BumpRateConfigVersion），让管理端登录 guard
// 与全局限流的 60 秒缓存立即失效 —— 改完立即生效，不用等缓存过期、更不用重启。
//
// 校验规则（契约 1.5）：
//   - *_enabled：只接受 "0" / "1"
//   - 秒/分钟/小时/次类参数：整数，1 ~ 1000000（对应组的开关关闭时允许 0）
//   - 未知键忽略（不报错，允许多传）
//   - 已知键的非法值整单拒绝（400），避免把错值写进库

import (
	"context"
	"strconv"
	"strings"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// rateLimitToggleKeys 是契约 1.1 的 10 个开关（顺序即 GET 输出顺序）。
var rateLimitToggleKeys = []string{
	"rate_login_enabled",
	"rate_token_login_enabled",
	"rate_register_enabled",
	"rate_verify_enabled",
	"rate_captcha_challenge_enabled",
	"rate_payment_notify_enabled",
	"rate_payment_ops_enabled",
	"rate_sub_reset_enabled",
	"rate_admin_login_enabled",
	"rate_global_enabled",
}

// rateLimitParamKeys 是契约 1.2 的 22 个参数。
var rateLimitParamKeys = []string{
	"rate_login_max_attempts",
	"rate_login_lock_seconds",
	"rate_token_login_per_minute",
	"rate_register_ip_hourly",
	"rate_verify_max_attempts",
	"rate_verify_lock_seconds",
	"rate_captcha_challenge_per_minute",
	"rate_payment_notify_per_minute",
	"rate_payment_ops_per_minute",
	"rate_sub_reset_interval_hours",
	"rate_code_global_hourly",
	"rate_admin_login_max_attempts",
	"rate_admin_login_lock_seconds",
	"rate_admin_login_ip_per_minute",
	"rate_admin_login_ip_fail_max",
	"rate_admin_login_ip_fail_window_seconds",
	"rate_admin_login_global_fail_max",
	"rate_admin_login_global_fail_window_seconds",
	"rate_admin_login_global_cooldown_seconds",
	"rate_global_rps",
	"rate_global_burst",
	"rate_global_max_ips",
	// 2026-12 限流重写：固定窗口每 IP 每分钟上限 + 模板 + 封禁时长 + 404 探测上限。
	"rate_ip_per_minute",
	"rate_ban_minutes",
	"rate_probe_per_minute",
}

// rateLimitPresetKey 是三档模板键（loose / standard / strict，空 = 未选模板）。
const rateLimitPresetKey = "rate_preset"

// rateLimitExistingKeys 是契约 1.3 的既有项（语义不动，只是要能被本 API 读到/写回，
// 供后台统一呈现；任务 A 不改变它们的行为）。
var rateLimitExistingKeys = []string{
	"rate_code_interval",
	"rate_code_per_day",
	"rate_code_ip_hourly",
	"rate_discount_per_minute",
	"rate_discount_max_attempts",
	"rate_discount_lock_seconds",
	"rate_discount_fail_per_day",
	"rate_discount_ip_fail_hourly",
	"rate_redeem_max_attempts",
	"rate_redeem_lock_seconds",
}

// rateLimitAllKeys 是 GET/PUT 覆盖的全部键（开关 → 参数 → 模板 → 既有项）。
func rateLimitAllKeys() []string {
	out := make([]string, 0, len(rateLimitToggleKeys)+len(rateLimitParamKeys)+len(rateLimitExistingKeys)+1)
	out = append(out, rateLimitToggleKeys...)
	out = append(out, rateLimitParamKeys...)
	out = append(out, rateLimitPresetKey)
	out = append(out, rateLimitExistingKeys...)
	return out
}

// rateLimitDefaults 是缺失配置时的回填值。
//
// 数值逐条对齐安全改造共享契约（2026-12-01）1.1 / 1.2 / 1.3。
// 刻意在 admin 包内重复一份而不是依赖 api 包：api 正向依赖 admin（UserExtras 注入
// admin.UserPanelOps），admin 反向 import api 会形成循环。改动契约默认值时两处同步：
//   - internal/handler/api/ratelimit.go 的 defaultRate* 常量
//   - internal/handler/admin/login_guard.go 的 defaultLogin* 常量
//   - internal/httpx/global_ratelimit.go 的 defaultGlobalRate* 常量
var rateLimitDefaults = map[string]string{
	// 1.1 开关（默认全开）
	"rate_login_enabled":             "1",
	"rate_token_login_enabled":       "1",
	"rate_register_enabled":          "1",
	"rate_verify_enabled":            "1",
	"rate_captcha_challenge_enabled": "1",
	"rate_payment_notify_enabled":    "1",
	"rate_payment_ops_enabled":       "1",
	"rate_sub_reset_enabled":         "1",
	"rate_admin_login_enabled":       "1",
	"rate_global_enabled":            "1",
	// 1.2 参数
	"rate_login_max_attempts":                     "5",
	"rate_login_lock_seconds":                     "300",
	"rate_token_login_per_minute":                 "30",
	"rate_register_ip_hourly":                     "10",
	"rate_verify_max_attempts":                    "10",
	"rate_verify_lock_seconds":                    "300",
	"rate_captcha_challenge_per_minute":           "30",
	"rate_payment_notify_per_minute":              "60",
	"rate_payment_ops_per_minute":                 "20",
	"rate_sub_reset_interval_hours":               "24",
	"rate_code_global_hourly":                     "200",
	"rate_admin_login_max_attempts":               "5",
	"rate_admin_login_lock_seconds":               "900",
	"rate_admin_login_ip_per_minute":              "30",
	"rate_admin_login_ip_fail_max":                "10",
	"rate_admin_login_ip_fail_window_seconds":     "600",
	"rate_admin_login_global_fail_max":            "100",
	"rate_admin_login_global_fail_window_seconds": "300",
	"rate_admin_login_global_cooldown_seconds":    "120",
	"rate_global_rps":                             "5",
	"rate_global_burst":                           "20",
	"rate_global_max_ips":                         "20000",
	// 2026-12 限流重写：每分钟 300 次；第 3 次起封 30 分钟；404 探测每分钟 20 次。
	"rate_ip_per_minute":    "300",
	"rate_ban_minutes":      "30",
	"rate_probe_per_minute": "20",
	rateLimitPresetKey:      "",
	// 1.3 既有项（与 api 包 / PHP 现状同值）
	"rate_code_interval":           "60",
	"rate_code_per_day":            "10",
	"rate_code_ip_hourly":          "20",
	"rate_discount_per_minute":     "10",
	"rate_discount_max_attempts":   "10",
	"rate_discount_lock_seconds":   "900",
	"rate_discount_fail_per_day":   "50",
	"rate_discount_ip_fail_hourly": "100",
	"rate_redeem_max_attempts":     "5",
	"rate_redeem_lock_seconds":     "300",
}

// rateParamToggle 把参数映射到它所服务的开关（用于「开关关闭时允许 0」的判定）。
// 不在表里的参数（rate_code_* / rate_discount_* / rate_redeem_* / rate_code_global_hourly）
// 没有对应开关，允许写 0（既有语义：<= 0 表示该项不限）。
var rateParamToggle = map[string]string{
	"rate_login_max_attempts":                     "rate_login_enabled",
	"rate_login_lock_seconds":                     "rate_login_enabled",
	"rate_token_login_per_minute":                 "rate_token_login_enabled",
	"rate_register_ip_hourly":                     "rate_register_enabled",
	"rate_verify_max_attempts":                    "rate_verify_enabled",
	"rate_verify_lock_seconds":                    "rate_verify_enabled",
	"rate_captcha_challenge_per_minute":           "rate_captcha_challenge_enabled",
	"rate_payment_notify_per_minute":              "rate_payment_notify_enabled",
	"rate_payment_ops_per_minute":                 "rate_payment_ops_enabled",
	"rate_sub_reset_interval_hours":               "rate_sub_reset_enabled",
	"rate_admin_login_max_attempts":               "rate_admin_login_enabled",
	"rate_admin_login_lock_seconds":               "rate_admin_login_enabled",
	"rate_admin_login_ip_per_minute":              "rate_admin_login_enabled",
	"rate_admin_login_ip_fail_max":                "rate_admin_login_enabled",
	"rate_admin_login_ip_fail_window_seconds":     "rate_admin_login_enabled",
	"rate_admin_login_global_fail_max":            "rate_admin_login_enabled",
	"rate_admin_login_global_fail_window_seconds": "rate_admin_login_enabled",
	"rate_admin_login_global_cooldown_seconds":    "rate_admin_login_enabled",
	"rate_global_rps":                             "rate_global_enabled",
	"rate_global_burst":                           "rate_global_enabled",
	"rate_global_max_ips":                         "rate_global_enabled",
	"rate_ip_per_minute":                          "rate_global_enabled",
	"rate_ban_minutes":                            "rate_global_enabled",
}

// maxRateLimitValue 是参数上限（契约 1.5：1 ~ 1000000）。
const maxRateLimitValue = 1000000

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

// show 读全部 rate_* 并补默认值。
func (d *RateLimitDomain) show(c *gin.Context) {
	keys := rateLimitAllKeys()
	values, err := d.store.SiteConfigMany(ctxOf(c), keys)
	if err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "读取限流配置失败", "data", nil)), 500)
		return
	}
	out := &jsObj{}
	for _, k := range keys {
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
	keys := rateLimitAllKeys()
	existing, err := d.store.SiteConfigMany(ctxOf(c), keys)
	if err != nil {
		writeJSONStatus(c, phpEncode(jo("code", 500, "msg", "读取限流配置失败", "data", nil)), 500)
		return
	}

	// 选了三档模板：把每分钟上限与封禁时长按档位一并写入（同一次提交里的
	// 手填值以模板为准 —— 模板就是「一键套用」，否则保存后档位和参数会互相矛盾）。
	//
	// 空串在 jsonInput 里已被规范成 nil（PHP ConvertEmptyStringsToNull 口径），
	// 所以这里要单独看「键存在但值为 nil」= 清空模板。
	presetRaw, presetPresent := payload[rateLimitPresetKey]
	presetName := ""
	if presetPresent && presetRaw != nil {
		s, ok := rateLimitRawString(presetRaw)
		if !ok {
			writeJSONStatus(c, phpEncode(jo("code", 400, "msg", rateLimitPresetKey+" 的值非法", "data", nil)), 400)
			return
		}
		presetName = strings.TrimSpace(s)
	}
	if presetName != "" {
		preset, ok := httpx.RatePresetByName(presetName)
		if !ok {
			writeJSONStatus(c, phpEncode(jo("code", 400, "msg", rateLimitPresetKey+" 只接受 loose / standard / strict 或空值", "data", nil)), 400)
			return
		}
		payload[rateLimitPresetKey] = presetName
		payload["rate_ip_per_minute"] = strconv.Itoa(preset.PerMinute)
		payload["rate_ban_minutes"] = strconv.Itoa(preset.BanMinutes)
	} else if presetPresent {
		// 清空模板：把空串显式写回（nil 会被跳过，等于没保存）。
		payload[rateLimitPresetKey] = ""
	}

	kv := make([]KV, 0, len(payload))
	for _, k := range keys {
		raw, present := payload[k]
		if !present {
			continue
		}
		if raw == nil {
			// 只有模板键允许「键存在、值为 nil」= 清空；其它键 nil 视为未提交。
			if k == rateLimitPresetKey {
				empty := ""
				kv = append(kv, KV{Key: k, Value: &empty})
			}
			continue
		}
		value, ok, msg := validateRateLimitValue(k, raw, payload, existing)
		if !ok {
			writeJSONStatus(c, phpEncode(jo("code", 400, "msg", msg, "data", nil)), 400)
			return
		}
		v := value
		kv = append(kv, KV{Key: k, Value: &v})
	}

	// 未知键忽略（不报错、不写入）—— 契约 1.5 允许前端多传。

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
func validateRateLimitValue(key string, raw any, payload map[string]any, existing map[string]string) (string, bool, string) {
	s, ok := rateLimitRawString(raw)
	if !ok {
		return "", false, key + " 的值非法"
	}
	s = strings.TrimSpace(s)

	if isRateToggleKey(key) {
		if s != "0" && s != "1" {
			return "", false, key + " 只接受 0 或 1"
		}
		return s, true, ""
	}

	// 模板键：空值（未选模板）或三档之一。
	if key == rateLimitPresetKey {
		if s != "" {
			if _, ok := httpx.RatePresetByName(s); !ok {
				return "", false, key + " 只接受 loose / standard / strict 或空值"
			}
		}
		return s, true, ""
	}

	// 参数键：整数 1 ~ 1000000；对应开关关闭时允许 0。
	n, err := strconv.Atoi(s)
	if err != nil {
		return "", false, key + " 必须是整数"
	}
	if n == 0 {
		if !rateParamZeroAllowed(key, payload, existing) {
			return "", false, key + " 必须在 1 ~ " + strconv.Itoa(maxRateLimitValue) + " 之间"
		}
		return "0", true, ""
	}
	if n < 0 || n > maxRateLimitValue {
		return "", false, key + " 必须在 1 ~ " + strconv.Itoa(maxRateLimitValue) + " 之间"
	}
	return strconv.Itoa(n), true, ""
}

// rateParamZeroAllowed 判断参数能否写 0：
//   - 没有对应开关的参数（既有 rate_code_* / rate_discount_* / rate_redeem_* 等）→ 允许；
//   - 有开关的参数 → 仅当该开关在「本次提交 + 库中现值」合并后为关闭时允许。
func rateParamZeroAllowed(paramKey string, payload map[string]any, existing map[string]string) bool {
	toggle, hasToggle := rateParamToggle[paramKey]
	if !hasToggle {
		return true
	}
	// 本次提交里带了开关就用它；否则用库里的值；都没有 = 默认开启。
	if raw, ok := payload[toggle]; ok && raw != nil {
		if s, ok := rateLimitRawString(raw); ok {
			return strings.TrimSpace(s) == "0"
		}
		return false // 开关值本身非法，交给它自己的校验报错
	}
	if v := strings.TrimSpace(existing[toggle]); v != "" {
		return v == "0"
	}
	return false // 默认开启
}

// isRateToggleKey 判断是否为开关键。
func isRateToggleKey(key string) bool {
	for _, k := range rateLimitToggleKeys {
		if k == key {
			return true
		}
	}
	return false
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
