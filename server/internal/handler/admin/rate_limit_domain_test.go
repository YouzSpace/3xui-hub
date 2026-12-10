package admin

// 限流配置读写 API 的用例（Issue #187 限流参数减负：42 → 5）。
//
// 覆盖：
//  1. GET 返回且仅返回 5 个键，缺失的补默认值（默认值由代码填，落在 8~100）；
//  2. PUT 非法值整单拒绝（非整数、超范围、0）；
//  3. PUT 合法值写入 site_configs，返回保存后的全量；
//  4. 用户配置不受默认值区间约束（配 300 也照样保存，那是用户的决定）；
//  5. 未知键忽略（不报错、不写入；旧键由后端各处读取兜底，不从这里暴露）；
//  6. 保存后推进配置版本号（cache 失效的机制）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// fakeRateStore 是内存版 site_configs（只实现限流域用到的两个方法）。
type fakeRateStore struct {
	vals map[string]string
	set  [][]KV
}

func newFakeRateStore() *fakeRateStore { return &fakeRateStore{vals: map[string]string{}} }

func (s *fakeRateStore) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.vals[k]
	}
	return out, nil
}

func (s *fakeRateStore) SiteConfigSetMany(_ context.Context, kv []KV) error {
	s.set = append(s.set, kv)
	for _, item := range kv {
		if item.Value == nil {
			delete(s.vals, item.Key)
			continue
		}
		s.vals[item.Key] = *item.Value
	}
	return nil
}

func newRateDomain(t *testing.T) (*RateLimitDomain, *fakeRateStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := newFakeRateStore()
	return NewRateLimitDomain(store), store
}

// callRateLimits 发一次请求，返回状态码与解析后的响应体。
func callRateLimits(t *testing.T, d *RateLimitDomain, method, body string) (int, map[string]any) {
	t.Helper()
	r := gin.New()
	r.GET("/rate-limits", d.show)
	r.PUT("/rate-limits", d.save)

	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/rate-limits", nil)
	} else {
		req = httptest.NewRequest(method, "/rate-limits", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	var parsed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
	return rec.Code, parsed
}

// TestRateLimitsGetReturnsExactlyFiveKeys：GET 返回且仅返回 5 个键，缺失的补默认值。
func TestRateLimitsGetReturnsExactlyFiveKeys(t *testing.T) {
	d, store := newRateDomain(t)
	store.vals["rate_login_max_attempts"] = "7"

	code, body := callRateLimits(t, d, http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("GET 应 200，得到 %d", code)
	}
	if c, _ := body["code"].(float64); c != 0 {
		t.Fatalf("业务码应为 0，body=%v", body)
	}
	data, _ := body["data"].(map[string]any)
	if data == nil {
		t.Fatalf("响应缺少 data，body=%v", body)
	}
	// 键数必须正好等于 rateLimitKeys（Issue #187：42 → 少数几个）。
	if len(data) != len(rateLimitKeys) {
		t.Fatalf("GET 应返回 %d 个键，实际 %d 个: %v", len(rateLimitKeys), len(data), data)
	}
	// 库里有的用库值。
	if got := data["rate_login_max_attempts"]; got != "7" {
		t.Fatalf("rate_login_max_attempts 应为 7，得到 %v", got)
	}
	// 缺失的补默认值（默认值由代码填）。
	checks := map[string]string{
		"rate_ip_per_minute":      "60",
		"rate_probe_per_minute":   "8",
		"rate_login_lock_seconds": "300",
		"rate_register_ip_hourly": "10",
	}
	for k, want := range checks {
		if got, _ := data[k].(string); got != want {
			t.Fatalf("%s 默认值应为 %q，得到 %v", k, want, data[k])
		}
	}
	// 旧键不再暴露（设置页隐藏；后端各处读取兜底）。
	for _, old := range []string{"rate_global_rps", "rate_token_login_per_minute", "rate_code_interval"} {
		if _, ok := data[old]; ok {
			t.Fatalf("旧键 %s 不应再出现在 GET 里", old)
		}
	}
}

// TestRateLimitsDefaultsWithinEightToHundred：代码里填的默认值必须落在 8~100 之间。
//
// 这是「AI 改代码时的约束」，不是用户配置的约束：默认值不许写 3（太紧，正常用户
// 打不开页面），也不许写 300（太松，等于没限）。用户自己配多少都行。
//
// 首次部署（库里还没有这些键）时，GET 会自动回填这些默认值并显示在设置页 ——
// 所以默认值就是用户第一次看到的值，必须合理。
func TestRateLimitsDefaultsWithinEightToHundred(t *testing.T) {
	for _, k := range []string{"rate_ip_per_minute", "rate_probe_per_minute"} {
		if !perMinuteKeys[k] {
			t.Fatalf("%s 应属于每分钟类参数", k)
		}
		raw, ok := rateLimitDefaults[k]
		if !ok {
			t.Fatalf("%s 缺少默认值", k)
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("%s 默认值 %q 不是整数", k, raw)
		}
		if n < minRateDefaultPerMinute || n > maxRateDefaultPerMinute {
			t.Fatalf("%s 默认值 %d 超出 %d~%d 区间", k, n,
				minRateDefaultPerMinute, maxRateDefaultPerMinute)
		}
	}
}

// TestRateLimitsPutRejectsInvalid：非法值整单拒绝，且不落库。
func TestRateLimitsPutRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"参数非整数", `{"rate_ip_per_minute":"abc"}`},
		{"参数超上限", `{"rate_ip_per_minute":"1000001"}`},
		{"参数负数", `{"rate_register_ip_hourly":"-1"}`},
		{"参数写 0", `{"rate_login_max_attempts":"0"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, store := newRateDomain(t)
			code, body := callRateLimits(t, d, http.MethodPut, tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("非法值应 400，得到 %d body=%v", code, body)
			}
			if len(store.set) != 0 {
				t.Fatalf("非法请求不应写入 site_configs，实际写入 %d 批", len(store.set))
			}
		})
	}
}

// TestRateLimitsPutSavesAndReturnsFull：合法值写入并返回保存后的全量。
func TestRateLimitsPutSavesAndReturnsFull(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_ip_per_minute":"100","rate_login_max_attempts":"8"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("PUT 应 200，得到 %d body=%v", code, resp)
	}
	if got := store.vals["rate_ip_per_minute"]; got != "100" {
		t.Fatalf("未写入 rate_ip_per_minute=100，实际 %q", got)
	}
	if got := store.vals["rate_login_max_attempts"]; got != "8" {
		t.Fatalf("未写入 rate_login_max_attempts=8，实际 %q", got)
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil || data["rate_ip_per_minute"] != "100" {
		t.Fatalf("PUT 应返回保存后的全量，body=%v", resp)
	}
}

// TestRateLimitsPutAcceptsUserValueOutsideDefaults：用户配置不受默认值区间约束。
//
// 8~100 只约束代码填的默认值；用户想配 300（或 5）是他自己的决定，代码照存不误。
func TestRateLimitsPutAcceptsUserValueOutsideDefaults(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_ip_per_minute":"300","rate_probe_per_minute":"50"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("用户配置超默认区间应允许保存，得到 %d body=%v", code, resp)
	}
	if got := store.vals["rate_ip_per_minute"]; got != "300" {
		t.Fatalf("用户配置 300 应原样写入，实际 %q", got)
	}
	if got := store.vals["rate_probe_per_minute"]; got != "50" {
		t.Fatalf("用户配置 50 应原样写入，实际 %q", got)
	}
}

// TestRateLimitsPutIgnoresUnknownKeys：未知键（含旧键）忽略，不报错、不写入。
func TestRateLimitsPutIgnoresUnknownKeys(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_not_a_key":"5","rate_global_rps":"9","rate_ip_per_minute":"100"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("未知键应被忽略而非报错，得到 %d body=%v", code, resp)
	}
	for _, k := range []string{"rate_not_a_key", "rate_global_rps"} {
		if _, ok := store.vals[k]; ok {
			t.Fatalf("未知键 %s 不应写入 site_configs", k)
		}
	}
	if got := store.vals["rate_ip_per_minute"]; got != "100" {
		t.Fatalf("已知键应照常写入，实际 %q", got)
	}
}

// TestRateLimitsPutBumpsConfigVersion：保存后配置版本号必须推进（两处 60s 缓存失效的机制）。
func TestRateLimitsPutBumpsConfigVersion(t *testing.T) {
	d, _ := newRateDomain(t)
	before := httpx.RateConfigVersion()
	callRateLimits(t, d, http.MethodPut, `{"rate_ip_per_minute":"100"}`)
	after := httpx.RateConfigVersion()
	if after <= before {
		t.Fatalf("保存后版本号应推进：before=%d after=%d", before, after)
	}
}
