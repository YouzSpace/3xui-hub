package admin

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
)

type subRelayDNSCfg struct {
	*fakeSubRelayCfg
	readCalls int
	readErr   error
	writeErr  error
}

func (f *subRelayDNSCfg) SiteConfigMany(ctx context.Context, keys []string) (map[string]string, error) {
	f.readCalls++
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.fakeSubRelayCfg.SiteConfigMany(ctx, keys)
}

func (f *subRelayDNSCfg) SiteConfigSetMany(ctx context.Context, kvs []KV) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	return f.fakeSubRelayCfg.SiteConfigSetMany(ctx, kvs)
}

func TestSubRelaySettingsDNSTokenStatusNeverEchoesSecret(t *testing.T) {
	const secret = "cf_status_secret_9f8e7d6c"
	cfg := subRelayCfgWithKey()
	cfg.kv[dnsCFTokenKey] = secret
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relay-settings", nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("GET 设置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if strings.Contains(w.Body.String(), secret) {
		t.Fatalf("GET 响应不得回显 Token: %s", w.Body.String())
	}
	var data map[string]any
	subRelayData(t, env, &data)
	if got, ok := data["dns_cf_token_configured"].(bool); !ok || !got {
		t.Fatalf("dns_cf_token_configured = %#v，期望 true", data["dns_cf_token_configured"])
	}
	if _, exists := data[dnsCFTokenKey]; exists {
		t.Fatal("GET 响应不得包含 dns_cf_token 字段")
	}
	if len(data) != 11 {
		t.Fatalf("设置应返回 11 个键，实际 %d: %v", len(data), data)
	}
}

func TestSubRelaySettingsDNSTokenWriteSemantics(t *testing.T) {
	const oldToken = "cf_old_secret_111"
	const newToken = "cf_new_secret_222"
	cfg := subRelayCfgWithKey()
	cfg.kv[dnsCFTokenKey] = oldToken
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	for _, body := range []map[string]any{
		{},
		{"dns_cf_token": nil},
		{"dns_cf_token": ""},
		{"dns_cf_token": "   "},
		{"sub_relay_tunnel_origin_host": "origin.example.com"},
	} {
		w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", body)
		if w.Code != http.StatusOK || env.Code != 0 {
			t.Fatalf("保留 Token 的 PUT 失败: body=%v http=%d code=%d msg=%s", body, w.Code, env.Code, env.Msg)
		}
		if got := cfg.get(dnsCFTokenKey); got != oldToken {
			t.Fatalf("body=%v 不应覆盖旧 Token：库=%q", body, got)
		}
		if strings.Contains(w.Body.String(), oldToken) {
			t.Fatalf("响应不得回显旧 Token: %s", w.Body.String())
		}
	}

	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
		"dns_cf_token": "  " + newToken + "  ",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("覆盖 Token 失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got := cfg.get(dnsCFTokenKey); got != newToken {
		t.Fatalf("Token 应 trim 后覆盖：库=%q", got)
	}
	if strings.Contains(w.Body.String(), oldToken) || strings.Contains(w.Body.String(), newToken) {
		t.Fatalf("覆盖响应不得回显 Token: %s", w.Body.String())
	}
	var data map[string]any
	subRelayData(t, env, &data)
	if got, ok := data["dns_cf_token_configured"].(bool); !ok || !got {
		t.Fatalf("覆盖后 configured = %#v，期望 true", data["dns_cf_token_configured"])
	}

	for _, keys := range [][]string{subRelaySettingKeys, subscriptionSettingKeys} {
		for _, key := range keys {
			if key == dnsCFTokenKey {
				t.Fatal("dns_cf_token 不得进入设置通用白名单")
			}
		}
	}
}

func TestSubRelaySettingsDNSTokenValidation(t *testing.T) {
	const oldToken = "cf_keep_old_333"
	cases := []struct {
		name string
		raw  any
	}{
		{"超过 500 字符", strings.Repeat("x", 501)},
		{"尾部换行", "cf_bad_secret\n"},
		{"内部换行", "cf_bad\nsecret"},
		{"制表符", "cf_bad\tsecret"},
		{"NUL 控制字符", "cf_bad\x00secret"},
		{"内部空格", "cf_bad secret"},
		{"数字类型", 12345},
		{"布尔类型", true},
		{"对象类型", map[string]any{"value": "cf_bad_object"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := subRelayCfgWithKey()
			cfg.kv[dnsCFTokenKey] = oldToken
			d, _ := newSubRelayTestDomain(t, cfg, "")
			r := subRelayTestRouter(d)

			w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
				"dns_cf_token": tc.raw,
			})
			if w.Code != http.StatusBadRequest || env.Code != 400 {
				t.Fatalf("应 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
			}
			if got := cfg.get(dnsCFTokenKey); got != oldToken {
				t.Fatalf("非法输入不应覆盖旧 Token：库=%q", got)
			}
			if body := w.Body.String(); strings.Contains(body, oldToken) ||
				strings.Contains(body, "cf_bad") || strings.Contains(body, "cf_bad_object") {
				t.Fatalf("400 响应不得泄露 Token 内容: %s", body)
			}
		})
	}

	t.Run("500 字符边界可保存", func(t *testing.T) {
		const token = "a"
		cfg := subRelayCfgWithKey()
		d, _ := newSubRelayTestDomain(t, cfg, "")
		r := subRelayTestRouter(d)
		longToken := strings.Repeat(token, subRelayDNSTokenMaxLen)

		w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
			"dns_cf_token": longToken,
		})
		if w.Code != http.StatusOK || env.Code != 0 {
			t.Fatalf("500 字符 Token 应可保存: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
		}
		if got := cfg.get(dnsCFTokenKey); got != longToken {
			t.Fatalf("500 字符 Token 落库长度不符: %d", len(got))
		}
	})
}

func TestSubRelaySettingsDNSTokenErrorsDoNotLeak(t *testing.T) {
	const secret = "cf_error_secret_444"
	cfg := subRelayCfgWithKey()
	cfg.kv[dnsCFTokenKey] = "cf_old_safe_555"
	d, _ := newSubRelayTestDomain(t, cfg, "")
	d.cfgStore = &subRelayDNSCfg{
		fakeSubRelayCfg: cfg,
		writeErr:        errors.New("database rejected value=" + secret),
	}
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
		"dns_cf_token": secret,
	})
	if w.Code != http.StatusInternalServerError || env.Code != 500 {
		t.Fatalf("写库失败应 500，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got := cfg.get(dnsCFTokenKey); got != "cf_old_safe_555" {
		t.Fatalf("写库失败不应修改 Token：库=%q", got)
	}
	if strings.Contains(w.Body.String(), secret) || strings.Contains(logs.String(), secret) {
		t.Fatalf("响应或日志泄露了 Token: body=%s logs=%s", w.Body.String(), logs.String())
	}
}

func TestSubRelayInstallScriptDNSTokenBoundaries(t *testing.T) {
	assets := subRelayRepoAssets(t)

	t.Run("tunnel + ACME + 域名注入并 shell-quote", func(t *testing.T) {
		const token = "cf_token'quoted"
		cfg := subRelayCfgWithKey()
		cfg.kv[dnsCFTokenKey] = token
		d, store := newSubRelayTestDomain(t, cfg, assets)
		installToken := strings.Repeat("1", 40)
		store.put(SubRelay{
			ID: 1, Addr: "relay.example.com", Mode: subRelayModeTunnel, Port: 3999,
			CertMode: subRelayCertModeACME, Status: subRelayStatusNew, InstallToken: installToken,
		})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+installToken)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d：%s", w.Code, w.Body.String())
		}
		script := w.Body.String()
		if !strings.Contains(script, `DNS_CF_TOKEN='cf_token'\''quoted'`) {
			t.Fatalf("脚本未按 shell 单引号规则注入 Token")
		}
		subRelayAssertBashSyntax(t, script)
	})

	cases := []struct {
		name     string
		addr     string
		mode     string
		certMode string
	}{
		{"direct + ACME + 域名", "relay.example.com", subRelayModeDirect, subRelayCertModeACME},
		{"direct + 自签 + 域名", "relay.example.com", subRelayModeDirect, subRelayCertModeSelfSigned},
		{"tunnel + 自签 + 域名", "relay.example.com", subRelayModeTunnel, subRelayCertModeSelfSigned},
		{"tunnel + ACME + IPv4", "203.0.113.20", subRelayModeTunnel, subRelayCertModeACME},
		{"tunnel + ACME + IPv6", "2001:db8::20", subRelayModeTunnel, subRelayCertModeACME},
	}
	for _, tc := range cases {
		t.Run(tc.name+" 不注入", func(t *testing.T) {
			const secret = "cf_should_not_inject_666"
			cfg := subRelayCfgWithKey()
			cfg.kv[dnsCFTokenKey] = secret
			d, store := newSubRelayTestDomain(t, cfg, assets)
			counting := &subRelayDNSCfg{fakeSubRelayCfg: cfg}
			d.cfgStore = counting
			installToken := strings.Repeat("2", 40)
			store.put(SubRelay{
				ID: 1, Addr: tc.addr, Mode: tc.mode, Port: 8081,
				CertMode: tc.certMode, Status: subRelayStatusNew, InstallToken: installToken,
			})
			r := subRelayTestRouter(d)

			w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+installToken)
			if w.Code != http.StatusOK {
				t.Fatalf("脚本端点应 200，实际 %d：%s", w.Code, w.Body.String())
			}
			script := w.Body.String()
			if !strings.Contains(script, "DNS_CF_TOKEN=''") {
				t.Fatalf("非注入场景 DNS_CF_TOKEN 应为空")
			}
			if strings.Contains(script, secret) {
				t.Fatal("非注入场景不得泄露或注入 Token")
			}
			if counting.readCalls != 0 {
				t.Fatalf("非注入场景不应读取 Token，实际读取 %d 次", counting.readCalls)
			}
			subRelayAssertBashSyntax(t, script)
		})
	}
}

func TestSubRelayDNSTokenReadFailureFallsBackSafely(t *testing.T) {
	const secret = "cf_read_error_secret_777"
	assets := subRelayRepoAssets(t)
	cfg := subRelayCfgWithKey()
	d, store := newSubRelayTestDomain(t, cfg, assets)
	counting := &subRelayDNSCfg{
		fakeSubRelayCfg: cfg,
		readErr:         errors.New("site_configs read failed secret=" + secret),
	}
	d.cfgStore = counting
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	installToken := strings.Repeat("3", 40)
	store.put(SubRelay{
		ID: 1, Addr: "relay.example.com", Mode: subRelayModeTunnel, Port: 3999,
		CertMode: subRelayCertModeACME, Status: subRelayStatusNew, InstallToken: installToken,
	})
	r := subRelayTestRouter(d)

	w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+installToken)
	if w.Code != http.StatusOK {
		t.Fatalf("读取 Token 失败不应阻断安装脚本，实际 http=%d body=%s", w.Code, w.Body.String())
	}
	script := w.Body.String()
	if !strings.Contains(script, "DNS_CF_TOKEN=''") || strings.Contains(script, secret) {
		t.Fatal("读取 Token 失败时应回退空值且不得泄露错误内容")
	}
	if counting.readCalls != 1 {
		t.Fatalf("应只读取一次 Token，实际 %d", counting.readCalls)
	}
	subRelayAssertBashSyntax(t, script)

	w, env := subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relay-settings", nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("Token 读取失败时设置页仍应 200，实际 http=%d code=%d", w.Code, env.Code)
	}
	var data map[string]any
	subRelayData(t, env, &data)
	if got, ok := data["dns_cf_token_configured"].(bool); !ok || got {
		t.Fatalf("读取失败时 configured = %#v，期望 false", data["dns_cf_token_configured"])
	}
	if strings.Contains(w.Body.String(), secret) || strings.Contains(logs.String(), secret) {
		t.Fatalf("响应或日志泄露了读取错误中的 Token: body=%s logs=%s", w.Body.String(), logs.String())
	}
}
