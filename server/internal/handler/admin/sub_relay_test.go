package admin

// 订阅分发管理端 B2 的单测：不连数据库。
//
// 覆盖：
//   - 设置 GET 的 9 个配置缺省值与只读回源主机 + PUT 校验/保存/清空；
//   - 新增 → 取安装命令（token 40 位 hex、命令串可复制即用）、重复地址、非法模式；
//   - 列表字段、删除（第二次 404）；
//   - ProbeOnce 三态（200+[404] online / 200 无标记 offline / 连接失败 offline+error）；
//   - 安装脚本渲染（key/端口/模式替换、无残留占位符、错 token 404、bash -n 通过）。

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"controlhub-server/internal/subscription"

	"github.com/gin-gonic/gin"
)

const subRelayTestKey = "abcdefghijklmnopqrstuvwxyz0123456789ABCD"

// ---- fake store ----

type fakeSubRelayStore struct {
	mu      sync.Mutex
	rows    map[int64]*SubRelay
	nextID  int64
	updates []SubRelay
}

func newFakeSubRelayStore() *fakeSubRelayStore {
	return &fakeSubRelayStore{rows: map[int64]*SubRelay{}, nextID: 1}
}

func (f *fakeSubRelayStore) put(row SubRelay) *SubRelay {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row.ID == 0 {
		row.ID = f.nextID
		f.nextID++
	}
	cp := row
	f.rows[row.ID] = &cp
	return &cp
}

func (f *fakeSubRelayStore) List(context.Context) ([]SubRelay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]int64, 0, len(f.rows))
	for id := range f.rows {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]SubRelay, 0, len(ids))
	for _, id := range ids {
		out = append(out, *f.rows[id])
	}
	return out, nil
}

func (f *fakeSubRelayStore) Get(_ context.Context, id int64) (*SubRelay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return nil, sql.ErrNoRows
	}
	cp := *row
	return &cp, nil
}

func (f *fakeSubRelayStore) GetByToken(_ context.Context, token string) (*SubRelay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if token == "" {
		return nil, sql.ErrNoRows
	}
	for _, row := range f.rows {
		if row.InstallToken == token {
			cp := *row
			return &cp, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (f *fakeSubRelayStore) Create(_ context.Context, row SubRelay, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.rows {
		if existing.Addr == row.Addr {
			return 0, errSubRelayAddrExists
		}
	}
	id := f.nextID
	f.nextID++
	if row.CertMode == "" {
		row.CertMode = subRelayCertModeACME
	}
	row.ID = id
	row.CreatedAt = &now
	row.UpdatedAt = &now
	row.LastHeartbeatAt = nil
	cp := row
	f.rows[id] = &cp
	return id, nil
}

func (f *fakeSubRelayStore) Update(_ context.Context, row SubRelay, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, ok := f.rows[row.ID]
	if !ok {
		return sql.ErrNoRows
	}
	for id, other := range f.rows {
		if id != row.ID && other.Addr == row.Addr {
			return errSubRelayAddrExists
		}
	}
	if row.CertMode == "" {
		row.CertMode = subRelayCertModeACME
	}
	row.CreatedAt = existing.CreatedAt
	row.InstallToken = existing.InstallToken
	row.Status = subRelayStatusNew
	row.ConfigVersion = ""
	row.LastError = ""
	row.LastCheckAt = nil
	row.LastHeartbeatAt = nil
	row.UpdatedAt = &now
	cp := row
	f.rows[row.ID] = &cp
	f.updates = append(f.updates, cp)
	return nil
}

func (f *fakeSubRelayStore) UpdateInstallToken(_ context.Context, id int64, token string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return sql.ErrNoRows
	}
	row.InstallToken = token
	row.UpdatedAt = &now
	return nil
}

func (f *fakeSubRelayStore) UpdateProbe(_ context.Context, id int64, status, configVersion, lastError string, checkedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return sql.ErrNoRows
	}
	row.Status = status
	row.ConfigVersion = configVersion
	row.LastError = lastError
	row.LastCheckAt = &checkedAt
	row.UpdatedAt = &checkedAt
	f.updates = append(f.updates, *row)
	return nil
}

func (f *fakeSubRelayStore) RecordHeartbeat(_ context.Context, addr, configVersion string, heartbeatAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	host := normalizeSubRelayHost(addr)
	beat := heartbeatAt.UTC().Truncate(time.Second)
	cutoff := beat.Add(-subRelayHeartbeatThrottle)
	for _, row := range f.rows {
		if row.Mode != subRelayModeTunnel || normalizeSubRelayHost(row.Addr) != host {
			continue
		}
		throttled := row.LastHeartbeatAt != nil && row.LastHeartbeatAt.After(cutoff) &&
			row.Status == subRelayStatusOnline && row.ConfigVersion == configVersion
		if throttled {
			return nil
		}
		row.Status = subRelayStatusOnline
		row.ConfigVersion = configVersion
		row.LastError = ""
		row.LastCheckAt = &beat
		row.LastHeartbeatAt = &beat
		row.UpdatedAt = &beat
		f.updates = append(f.updates, *row)
		return nil
	}
	return nil
}

func (f *fakeSubRelayStore) Delete(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, id)
	return nil
}

// ---- fake site_configs ----

type fakeSubRelayCfg struct {
	mu sync.Mutex
	kv map[string]string
}

func newFakeSubRelayCfg() *fakeSubRelayCfg {
	return &fakeSubRelayCfg{kv: map[string]string{}}
}

func (f *fakeSubRelayCfg) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = f.kv[k]
	}
	return out, nil
}

func (f *fakeSubRelayCfg) SiteConfigSetMany(_ context.Context, kvs []KV) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, item := range kvs {
		if item.Value == nil {
			delete(f.kv, item.Key)
			continue
		}
		f.kv[item.Key] = *item.Value
	}
	return nil
}

func (f *fakeSubRelayCfg) get(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kv[key]
}

// ---- helpers ----

func newSubRelayTestDomain(t *testing.T, cfg *fakeSubRelayCfg, assetRoot string) (*SubRelayDomain, *fakeSubRelayStore) {
	t.Helper()
	store := newFakeSubRelayStore()
	loader := func(context.Context) (map[string]string, error) {
		cfg.mu.Lock()
		defer cfg.mu.Unlock()
		out := make(map[string]string, len(cfg.kv))
		for k, v := range cfg.kv {
			out[k] = v
		}
		return out, nil
	}
	settings := subscription.NewRelaySettingsWithLoader(loader, time.Minute)
	d := NewSubRelayDomainWithStore(SubRelayDeps{
		Settings:          settings,
		AssetRoot:         assetRoot,
		PanelURL:          "https://panel.example.com",
		RelayUpstreamHost: "203.0.113.10",
		Logger:            log.New(io.Discard, "", 0),
		Now:               func() time.Time { return time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC) },
	}, store)
	d.cfgStore = cfg
	return d, store
}

func subRelayTestRouter(d *SubRelayDomain) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	d.Register(r.Group("/admin-api"))
	d.RegisterPublic(r)
	return r
}

type subRelayEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func subRelayCall(t *testing.T, h http.Handler, method, path string, body any) (*httptest.ResponseRecorder, subRelayEnvelope) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	var env subRelayEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON（%s %s）: %v，body=%s", method, path, err, w.Body.String())
	}
	return w, env
}

// subRelayRawCall 用于返回非 JSON 的端点（安装脚本 / 纯文本 404）。
func subRelayRawCall(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func subRelayData(t *testing.T, env subRelayEnvelope, out any) {
	t.Helper()
	if len(env.Data) == 0 {
		t.Fatalf("响应缺少 data 字段")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		t.Fatalf("解析 data 失败: %v，raw=%s", err, string(env.Data))
	}
}

func subRelayRepoAssets(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "assets"))
	if err != nil {
		t.Fatalf("解析 assets 路径失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, subRelayInstallTemplate)); err != nil {
		t.Skipf("找不到安装脚本模板（打包环境跳过）: %v", err)
	}
	return dir
}

func subRelaySetPanelCert(t *testing.T, host string) {
	t.Helper()
	noBT := filepath.Join(t.TempDir(), "no-bt")
	t.Setenv("BT_PANEL_MARKER", noBT)
	t.Setenv("BT_NGINX_MARKER", noBT)
	certDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(certDir, host+".pem"), []byte("dummy-cert\n"), 0o600); err != nil {
		t.Fatalf("写测试证书失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(certDir, host+".key"), []byte("dummy-key\n"), 0o600); err != nil {
		t.Fatalf("写测试私钥失败: %v", err)
	}
	t.Setenv("CERT_DIR", certDir)
}

// ---- 设置 ----

func TestSubRelaySettingsDefaults(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relay-settings", nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("GET 设置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var data map[string]any
	subRelayData(t, env, &data)

	want := map[string]string{
		"sub_relay_enabled":             "0",
		"sub_panel_enabled":             "1",
		"sub_public_url":                "",
		"sub_relay_key":                 subRelayTestKey,
		"sub_relay_listen":              "0.0.0.0:1919",
		"sub_relay_tunnel_port":         "11919",
		"sub_relay_tunnel_connect_host": "",
		"sub_relay_tunnel_connect_port": "",
		"sub_relay_tunnel_origin_host":  "",
		"sub_relay_panel_host":          "203.0.113.10",
	}
	if len(data) != len(want)+1 {
		t.Fatalf("设置应返回 %d 个键（9 配置 + 1 只读面板主机 + 1 Token 状态），实际 %d: %v", len(want)+1, len(data), data)
	}
	for k, v := range want {
		if got, _ := data[k].(string); got != v {
			t.Errorf("%s = %q，期望 %q", k, got, v)
		}
	}
	if got, ok := data["dns_cf_token_configured"].(bool); !ok || got {
		t.Errorf("dns_cf_token_configured = %#v，期望 false", data["dns_cf_token_configured"])
	}
}

func TestSubRelaySettingsValidation(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
	}{
		{"非法 listen（没有端口）", map[string]any{"sub_relay_listen": "127.0.0.1"}},
		{"非法 listen（端口越界）", map[string]any{"sub_relay_listen": "127.0.0.1:99999"}},
		{"非法开关", map[string]any{"sub_relay_enabled": "maybe"}},
		{"非法订阅地址", map[string]any{"sub_public_url": "ftp://sub.example.com"}},
		{"非法隧道端口", map[string]any{"sub_relay_tunnel_port": 70000}},
		{"非法隧道端口小数", map[string]any{"sub_relay_tunnel_port": 11919.5}},
		{"非法隧道端口布尔", map[string]any{"sub_relay_tunnel_port": true}},
		{"非法回连地址 scheme", map[string]any{"sub_relay_tunnel_connect_host": "https://cnix.example.com"}},
		{"非法回连地址带端口", map[string]any{"sub_relay_tunnel_connect_host": "cnix.example.com:443"}},
		{"非法回连地址带路径", map[string]any{"sub_relay_tunnel_connect_host": "cnix.example.com/path"}},
		{"非法回连地址空格", map[string]any{"sub_relay_tunnel_connect_host": "cnix example.com"}},
		{"非法回连地址伪 IP", map[string]any{"sub_relay_tunnel_connect_host": "999.999.999.999"}},
		{"非法回连地址布尔", map[string]any{"sub_relay_tunnel_connect_host": false}},
		{"非法回连端口 0", map[string]any{"sub_relay_tunnel_connect_port": 0}},
		{"非法回连端口越界", map[string]any{"sub_relay_tunnel_connect_port": 65536}},
		{"非法回连端口小数", map[string]any{"sub_relay_tunnel_connect_port": 24443.5}},
		{"非法回连端口文案", map[string]any{"sub_relay_tunnel_connect_port": "abc"}},
		{"非法回连端口布尔", map[string]any{"sub_relay_tunnel_connect_port": true}},
		{"非法回源目标 scheme", map[string]any{"sub_relay_tunnel_origin_host": "https://origin.example.com"}},
		{"非法回源目标带端口", map[string]any{"sub_relay_tunnel_origin_host": "origin.example.com:443"}},
		{"非法回源目标带路径", map[string]any{"sub_relay_tunnel_origin_host": "origin.example.com/path"}},
		{"非法回源目标空格", map[string]any{"sub_relay_tunnel_origin_host": "origin example.com"}},
		{"非法回源目标伪 IP", map[string]any{"sub_relay_tunnel_origin_host": "999.999.999.999"}},
		{"非法回源目标布尔", map[string]any{"sub_relay_tunnel_origin_host": false}},
		{"非法密钥（太短）", map[string]any{"sub_relay_key": "short"}},
		{"非法密钥（含空白）", map[string]any{"sub_relay_key": "abc def ghi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newFakeSubRelayCfg()
			cfg.kv["sub_relay_key"] = subRelayTestKey
			d, _ := newSubRelayTestDomain(t, cfg, "")
			r := subRelayTestRouter(d)

			w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", tc.body)
			if w.Code != http.StatusBadRequest || env.Code != 400 {
				t.Fatalf("应 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
			}
		})
	}
}

func TestSubRelaySettingsSave(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	body := map[string]any{
		"sub_relay_enabled":             true,
		"sub_panel_enabled":             0,
		"sub_public_url":                "https://sub.example.com",
		"sub_relay_key":                 "newkey12345678",
		"sub_relay_listen":              "127.0.0.1:11919",
		"sub_relay_tunnel_port":         "12000",
		"sub_relay_tunnel_connect_host": "cnix.example.net",
		"sub_relay_tunnel_connect_port": "24443",
		"sub_relay_panel_host":          "readonly.invalid",
		"unknown_key":                   "ignored",
	}
	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", body)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("保存设置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}

	wantStored := map[string]string{
		"sub_relay_enabled":             "1",
		"sub_panel_enabled":             "0",
		"sub_public_url":                "https://sub.example.com",
		"sub_relay_key":                 "newkey12345678",
		"sub_relay_listen":              "127.0.0.1:11919",
		"sub_relay_tunnel_port":         "12000",
		"sub_relay_tunnel_connect_host": "cnix.example.net",
		"sub_relay_tunnel_connect_port": "24443",
	}
	for k, v := range wantStored {
		if got := cfg.get(k); got != v {
			t.Errorf("落库 %s = %q，期望 %q", k, got, v)
		}
	}
	if got := cfg.get("unknown_key"); got != "" {
		t.Errorf("白名单外的键不应落库，unknown_key = %q", got)
	}
	if got := cfg.get("sub_relay_panel_host"); got != "" {
		t.Errorf("只读面板主机不应落库，实际 %q", got)
	}

	// 保存后返回的是回读值，且 Reload 让缓存立即生效。
	var data map[string]any
	subRelayData(t, env, &data)
	if got, _ := data["sub_relay_listen"].(string); got != "127.0.0.1:11919" {
		t.Errorf("响应里的 listen = %q", got)
	}
	if got, _ := data["sub_relay_panel_host"].(string); got != "203.0.113.10" {
		t.Errorf("响应里的只读 panel_host = %q", got)
	}
}

func TestSubRelaySettingsConnectClear(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	cfg.kv["sub_relay_tunnel_connect_host"] = "cnix.example.net"
	cfg.kv["sub_relay_tunnel_connect_port"] = "24443"
	cfg.kv["sub_relay_tunnel_origin_host"] = "origin.example.net"
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
		"sub_relay_tunnel_connect_host": nil,
		"sub_relay_tunnel_connect_port": "",
		"sub_relay_tunnel_origin_host":  nil,
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("清空回连配置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got := cfg.get("sub_relay_tunnel_connect_host"); got != "" {
		t.Errorf("回连地址应清为空，实际 %q", got)
	}
	if got := cfg.get("sub_relay_tunnel_connect_port"); got != "" {
		t.Errorf("回连端口应清为空，实际 %q", got)
	}
	if got := cfg.get("sub_relay_tunnel_origin_host"); got != "" {
		t.Errorf("回源目标地址应清为空，实际 %q", got)
	}
	var data map[string]any
	subRelayData(t, env, &data)
	for _, key := range []string{
		"sub_relay_tunnel_connect_host",
		"sub_relay_tunnel_connect_port",
		"sub_relay_tunnel_origin_host",
	} {
		if got, ok := data[key].(string); !ok || got != "" {
			t.Errorf("%s 应返回空串，实际 %#v", key, data[key])
		}
	}
	if got, _ := data["sub_relay_panel_host"].(string); got != "203.0.113.10" {
		t.Errorf("清空回源目标后 panel_host 应回退上游主机，实际 %q", got)
	}
}

func TestSubRelaySettingsOriginHostAndPanelHost(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, _ := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	_, env := subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relay-settings", nil)
	var initial map[string]any
	subRelayData(t, env, &initial)
	if got, _ := initial["sub_relay_tunnel_origin_host"].(string); got != "" {
		t.Fatalf("未配置时 origin_host 应返回空串，实际 %q", got)
	}
	if got, _ := initial["sub_relay_panel_host"].(string); got != "203.0.113.10" {
		t.Fatalf("未配置时 panel_host 应回退上游主机，实际 %q", got)
	}

	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
		"sub_relay_tunnel_origin_host": " origin.example.net ",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("保存回源目标失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got := cfg.get("sub_relay_tunnel_origin_host"); got != "origin.example.net" {
		t.Fatalf("回源目标应去空白后落库，实际 %q", got)
	}

	_, env = subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relay-settings", nil)
	var configured map[string]any
	subRelayData(t, env, &configured)
	if got, _ := configured["sub_relay_tunnel_origin_host"].(string); got != "origin.example.net" {
		t.Fatalf("GET origin_host = %q，期望 origin.example.net", got)
	}
	if got, _ := configured["sub_relay_panel_host"].(string); got != "origin.example.net" {
		t.Fatalf("GET 配置后的有效 panel_host = %q，期望 origin.example.net", got)
	}

	w, env = subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", map[string]any{
		"sub_relay_tunnel_origin_host": "",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("清空回源目标失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got := cfg.get("sub_relay_tunnel_origin_host"); got != "" {
		t.Fatalf("空串应清空回源目标，实际 %q", got)
	}
	var cleared map[string]any
	subRelayData(t, env, &cleared)
	if got, _ := cleared["sub_relay_panel_host"].(string); got != "203.0.113.10" {
		t.Fatalf("清空后 panel_host 应回退上游主机，实际 %q", got)
	}
}

// ---- 新增 / 命令 / 列表 / 删除 ----

func TestSubRelayCreateAndCommand(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, store := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", map[string]any{
		"addr": "relay1.example.com",
		"mode": "direct",
		"port": 8443,
		"note": "香港",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("新增前置机失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var created struct {
		ID           int64  `json:"id"`
		InstallToken string `json:"install_token"`
		CertMode     string `json:"cert_mode"`
	}
	subRelayData(t, env, &created)
	if created.ID <= 0 {
		t.Fatalf("id 非法: %d", created.ID)
	}
	if len(created.InstallToken) != 40 {
		t.Fatalf("install_token 应为 40 位，实际 %q", created.InstallToken)
	}
	if strings.Trim(created.InstallToken, "0123456789abcdef") != "" {
		t.Fatalf("install_token 应为小写 hex，实际 %q", created.InstallToken)
	}
	if created.CertMode != subRelayCertModeACME {
		t.Fatalf("缺省 cert_mode 应为 acme，实际 %q", created.CertMode)
	}

	// 命令串可直接复制执行：优先走前置机自身域名，失败再回退面板地址。
	w, env = subRelayCall(t, r, http.MethodGet,
		fmt.Sprintf("/admin-api/sub-relays/%d/command", created.ID), nil)
	if env.Code != 0 {
		t.Fatalf("取安装命令失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var cmd struct {
		InstallCommand string `json:"install_command"`
		InstallToken   string `json:"install_token"`
	}
	subRelayData(t, env, &cmd)
	wantCmd := "{ curl -fsSL --connect-timeout 5 --max-time 30 https://relay1.example.com:8443/sub-relay/install.sh?t=" +
		created.InstallToken + " || curl -fsSL https://panel.example.com/sub-relay/install.sh?t=" +
		created.InstallToken + "; } | sudo bash"
	if cmd.InstallCommand != wantCmd {
		t.Errorf("安装命令 = %q，期望 %q", cmd.InstallCommand, wantCmd)
	}
	if cmd.InstallToken != created.InstallToken {
		t.Errorf("命令里的 token = %q，期望 %q", cmd.InstallToken, created.InstallToken)
	}

	// 列表字段齐全，last_check_at 未探测时为 null。
	_, env = subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relays", nil)
	if env.Code != 0 {
		t.Fatalf("列表失败: code=%d msg=%s", env.Code, env.Msg)
	}
	var list struct {
		Items []struct {
			ID            int64   `json:"id"`
			Addr          string  `json:"addr"`
			Mode          string  `json:"mode"`
			CertMode      string  `json:"cert_mode"`
			Port          int     `json:"port"`
			Note          string  `json:"note"`
			Status        string  `json:"status"`
			ConfigVersion string  `json:"config_version"`
			LastCheckAt   *string `json:"last_check_at"`
			LastHeartbeat *string `json:"last_heartbeat_at"`
			LastError     string  `json:"last_error"`
		} `json:"items"`
	}
	subRelayData(t, env, &list)
	if len(list.Items) != 1 {
		t.Fatalf("列表应有 1 行，实际 %d", len(list.Items))
	}
	item := list.Items[0]
	if item.Addr != "relay1.example.com" || item.Mode != "direct" || item.CertMode != "acme" || item.Port != 8443 ||
		item.Note != "香港" || item.Status != "unknown" || item.LastCheckAt != nil || item.LastHeartbeat != nil ||
		item.LastError != "" {
		t.Errorf("列表字段不符: %+v", item)
	}

	// 重复地址
	w, env = subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", map[string]any{
		"addr": "relay1.example.com",
	})
	if w.Code != http.StatusBadRequest || env.Code != 400 || env.Msg != "该地址已存在" {
		t.Fatalf("重复地址应 400「该地址已存在」，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}

	// 非法模式 / 带 scheme 的地址
	for _, body := range []map[string]any{
		{"addr": "relay2.example.com", "mode": "socks"},
		{"addr": "http://relay3.example.com"},
		{"addr": "relay4.example.com:443"},
		{"addr": "relay5.example.com", "port": 8443.5},
		{"addr": "relay6.example.com", "port": true},
		{"addr": ""},
		{"addr": "203.0.113.30", "cert_mode": "selfsigned"},
	} {
		w, env = subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", body)
		if w.Code != http.StatusBadRequest || env.Code != 400 {
			t.Errorf("非法新增 %v 应 400，实际 http=%d code=%d msg=%s", body, w.Code, env.Code, env.Msg)
		}
	}

	if got := len(store.rows); got != 1 {
		t.Errorf("非法请求不应落库，当前 %d 行", got)
	}
}

func TestSubRelayCreateSelfSigned(t *testing.T) {
	cfg := subRelayCfgWithKey()
	d, store := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", map[string]any{
		"addr":      "Relay.Example.com",
		"mode":      "tunnel",
		"port":      3999,
		"cert_mode": "selfsigned",
		"note":      "自签",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("新增自签前置机失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var created struct {
		ID       int64  `json:"id"`
		CertMode string `json:"cert_mode"`
	}
	subRelayData(t, env, &created)
	if created.CertMode != subRelayCertModeSelfSigned {
		t.Fatalf("POST 应返回 cert_mode=selfsigned，实际 %q", created.CertMode)
	}
	row, err := store.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("读取新增行失败: %v", err)
	}
	if row.CertMode != subRelayCertModeSelfSigned || row.Addr != "Relay.Example.com" {
		t.Fatalf("落库字段不对: %+v", row)
	}

	_, env = subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relays", nil)
	var list struct {
		Items []struct {
			CertMode string `json:"cert_mode"`
		} `json:"items"`
	}
	subRelayData(t, env, &list)
	if len(list.Items) != 1 || list.Items[0].CertMode != subRelayCertModeSelfSigned {
		t.Fatalf("列表应返回 cert_mode=selfsigned，实际 %+v", list.Items)
	}
}

func TestSubRelayIPv6Address(t *testing.T) {
	cfg := subRelayCfgWithKey()
	d, store := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", map[string]any{
		"addr":      "2001:db8::77",
		"mode":      "direct",
		"port":      8081,
		"cert_mode": "acme",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("新增 IPv6 前置机失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	subRelayData(t, env, &created)

	path := fmt.Sprintf("/admin-api/sub-relays/%d", created.ID)
	w, env = subRelayCall(t, r, http.MethodPut, path, map[string]any{
		"addr":      "::ffff:192.0.2.77",
		"cert_mode": "acme",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("更新 IPv6 前置机失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	w, _ = subRelayCall(t, r, http.MethodPut, path, map[string]any{
		"cert_mode": "selfsigned",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("IPv6 地址不支持自签证书，应 400，实际 %d", w.Code)
	}
	row, err := store.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("读取 IPv6 前置机失败: %v", err)
	}
	if row.Addr != "::ffff:192.0.2.77" || row.CertMode != subRelayCertModeACME {
		t.Fatalf("IPv6 更新落库不对: %+v", row)
	}
}

func TestSubRelayUpdate(t *testing.T) {
	cfg := subRelayCfgWithKey()
	d, store := newSubRelayTestDomain(t, cfg, "")
	r := subRelayTestRouter(d)
	first := store.put(SubRelay{
		Addr:          "relay1.example.com",
		Mode:          subRelayModeDirect,
		CertMode:      subRelayCertModeACME,
		Port:          443,
		Status:        subRelayStatusOnline,
		ConfigVersion: "v1",
		LastError:     "old error",
		InstallToken:  strings.Repeat("f", 40),
	})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	first.LastCheckAt = &now
	first.LastHeartbeatAt = &now
	store.mu.Lock()
	store.rows[first.ID] = first
	store.mu.Unlock()
	second := store.put(SubRelay{
		Addr:     "relay2.example.com",
		Mode:     subRelayModeDirect,
		Port:     443,
		Status:   subRelayStatusNew,
		CertMode: subRelayCertModeACME,
	})

	path := fmt.Sprintf("/admin-api/sub-relays/%d", first.ID)
	w, env := subRelayCall(t, r, http.MethodPut, path, map[string]any{
		"addr":      "relay-new.example.com",
		"mode":      "tunnel",
		"port":      3999,
		"cert_mode": "selfsigned",
		"note":      "新备注",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("更新失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var updated struct {
		ID            int64   `json:"id"`
		Addr          string  `json:"addr"`
		Mode          string  `json:"mode"`
		CertMode      string  `json:"cert_mode"`
		Port          int     `json:"port"`
		Note          string  `json:"note"`
		Status        string  `json:"status"`
		ConfigVersion string  `json:"config_version"`
		LastCheckAt   *string `json:"last_check_at"`
		LastHeartbeat *string `json:"last_heartbeat_at"`
		LastError     string  `json:"last_error"`
	}
	subRelayData(t, env, &updated)
	if updated.ID != first.ID || updated.Addr != "relay-new.example.com" ||
		updated.Mode != subRelayModeTunnel || updated.CertMode != subRelayCertModeSelfSigned ||
		updated.Port != 3999 || updated.Note != "新备注" {
		t.Fatalf("更新响应字段不对: %+v", updated)
	}
	if updated.Status != subRelayStatusNew || updated.ConfigVersion != "" ||
		updated.LastCheckAt != nil || updated.LastHeartbeat != nil || updated.LastError != "" {
		t.Fatalf("更新后探测状态应清空: %+v", updated)
	}
	stored, err := store.Get(context.Background(), first.ID)
	if err != nil {
		t.Fatalf("读取更新行失败: %v", err)
	}
	if stored.InstallToken != strings.Repeat("f", 40) {
		t.Fatalf("更新不应改安装 token，实际 %q", stored.InstallToken)
	}
	if stored.LastHeartbeatAt != nil {
		t.Fatalf("更新后 last_heartbeat_at 应清空: %v", stored.LastHeartbeatAt)
	}

	// 省略字段保留原值。
	w, env = subRelayCall(t, r, http.MethodPut, path, map[string]any{"note": "只改备注"})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("部分更新失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var partial map[string]any
	subRelayData(t, env, &partial)
	if partial["addr"] != "relay-new.example.com" || partial["cert_mode"] != subRelayCertModeSelfSigned ||
		partial["note"] != "只改备注" {
		t.Fatalf("部分更新不应覆盖未传字段: %v", partial)
	}

	// 改成已存在地址 → 400 且不落库。
	w, env = subRelayCall(t, r, http.MethodPut, path, map[string]any{"addr": second.Addr})
	if w.Code != http.StatusBadRequest || env.Code != 400 || env.Msg != "该地址已存在" {
		t.Fatalf("重复地址应 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	stored, _ = store.Get(context.Background(), first.ID)
	if stored.Addr != "relay-new.example.com" {
		t.Fatalf("重复地址失败不应改库，实际 addr=%q", stored.Addr)
	}

	// 自签模式不允许改成 IP。
	w, env = subRelayCall(t, r, http.MethodPut, path, map[string]any{"addr": "203.0.113.77"})
	if w.Code != http.StatusBadRequest || env.Code != 400 {
		t.Fatalf("自签证书改 IP 应 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"非法模式", map[string]any{"mode": "socks"}},
		{"非法端口", map[string]any{"port": 70000}},
		{"非法端口小数", map[string]any{"port": 3999.5}},
		{"非法端口布尔", map[string]any{"port": true}},
		{"非法证书模式", map[string]any{"cert_mode": "other"}},
		{"空地址", map[string]any{"addr": nil}},
		{"非法地址", map[string]any{"addr": "https://bad.example.com"}},
		{"备注过长", map[string]any{"note": strings.Repeat("长", 129)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, env := subRelayCall(t, r, http.MethodPut, path, tc.body)
			if w.Code != http.StatusBadRequest || env.Code != 400 {
				t.Fatalf("应 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
			}
		})
	}

	w, _ = subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relays/999", map[string]any{"note": "x"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在的前置机应 404，实际 %d", w.Code)
	}
}

func TestSubRelayPerRelayCNIXConfig(t *testing.T) {
	assets := subRelayRepoAssets(t)
	cfg := subRelayCfgWithKey()
	cfg.kv["sub_relay_tunnel_port"] = "11919"
	cfg.kv["sub_relay_tunnel_connect_host"] = "global-cnix.example.com"
	cfg.kv["sub_relay_tunnel_connect_port"] = "11111"
	cfg.kv["sub_relay_tunnel_origin_host"] = "global-origin.example.com"
	d, store := newSubRelayTestDomain(t, cfg, assets)
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", map[string]any{
		"addr":                "relay.example.com",
		"mode":                "tunnel",
		"port":                3999,
		"cert_mode":           "acme",
		"tunnel_connect_host": "cnix.relay.example.com",
		"tunnel_connect_port": 26162,
		"tunnel_origin_host":  "origin.relay.example.com",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("新增带 CNIX 覆盖的前置机失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var created struct {
		ID           int64  `json:"id"`
		InstallToken string `json:"install_token"`
	}
	subRelayData(t, env, &created)

	row, err := store.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("读取新增前置机失败: %v", err)
	}
	if row.TunnelConnectHost != "cnix.relay.example.com" || row.TunnelConnectPort != 26162 ||
		row.TunnelOriginHost != "origin.relay.example.com" {
		t.Fatalf("逐台 CNIX 参数未落库: %+v", row)
	}

	_, env = subRelayCall(t, r, http.MethodGet, "/admin-api/sub-relays", nil)
	var list struct {
		Items []struct {
			ID                int64  `json:"id"`
			TunnelConnectHost string `json:"tunnel_connect_host"`
			TunnelConnectPort *int   `json:"tunnel_connect_port"`
			TunnelOriginHost  string `json:"tunnel_origin_host"`
		} `json:"items"`
	}
	subRelayData(t, env, &list)
	if len(list.Items) != 1 || list.Items[0].TunnelConnectHost != "cnix.relay.example.com" ||
		list.Items[0].TunnelConnectPort == nil || *list.Items[0].TunnelConnectPort != 26162 ||
		list.Items[0].TunnelOriginHost != "origin.relay.example.com" {
		t.Fatalf("列表未返回逐台 CNIX 参数: %+v", list.Items)
	}

	script := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+created.InstallToken).Body.String()
	for _, want := range []string{
		"TUNNEL_HOST='cnix.relay.example.com'",
		"TUNNEL_PORT='26162'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("逐台 CNIX 覆盖未进入安装脚本，缺少 %q", want)
		}
	}
	if strings.Contains(script, "TUNNEL_HOST='global-cnix.example.com'") ||
		strings.Contains(script, "TUNNEL_PORT='11111'") || strings.Contains(script, "origin.relay.example.com") {
		t.Fatal("安装脚本不应继续使用全局 CNIX 值或写入回源目标地址")
	}

	path := fmt.Sprintf("/admin-api/sub-relays/%d", created.ID)
	w, env = subRelayCall(t, r, http.MethodPut, path, map[string]any{
		"tunnel_connect_host": "",
		"tunnel_connect_port": "",
		"tunnel_origin_host":  "",
	})
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("清空逐台 CNIX 覆盖失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	row, err = store.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("读取清空后的前置机失败: %v", err)
	}
	if row.TunnelConnectHost != "" || row.TunnelConnectPort != 0 || row.TunnelOriginHost != "" {
		t.Fatalf("逐台 CNIX 覆盖应清空: %+v", row)
	}
	script = subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+created.InstallToken).Body.String()
	for _, want := range []string{
		"TUNNEL_HOST='global-cnix.example.com'",
		"TUNNEL_PORT='11111'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("清空覆盖后应回退全局 CNIX 设置，缺少 %q", want)
		}
	}

	for name, body := range map[string]map[string]any{
		"入口地址带协议": {"addr": "bad1.example.com", "tunnel_connect_host": "https://cnix.example.com"},
		"入口端口越界":  {"addr": "bad2.example.com", "tunnel_connect_port": 70000},
		"回源地址带路径": {"addr": "bad3.example.com", "tunnel_origin_host": "origin.example.com/path"},
	} {
		w, _ = subRelayCall(t, r, http.MethodPost, "/admin-api/sub-relays", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s：应 400，实际 %d", name, w.Code)
		}
	}
}

func TestSubRelayCommandInfersPanelBaseFromRequest(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, store := newSubRelayTestDomain(t, cfg, "")
	d.panelURL = "" // 未配置 APP_URL 时按请求头推断
	row := store.put(SubRelay{Addr: "relay.example.com", Mode: "direct", Port: 443,
		Status: "unknown", InstallToken: strings.Repeat("c", 40)})
	r := subRelayTestRouter(d)

	req := httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/admin-api/sub-relays/%d/command", row.ID), nil)
	req.Host = "panel.local:8080"
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var env subRelayEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	var cmd struct {
		InstallCommand string `json:"install_command"`
	}
	subRelayData(t, env, &cmd)
	if !strings.Contains(cmd.InstallCommand,
		"|| curl -fsSL https://panel.local:8080/sub-relay/install.sh?t=") {
		t.Errorf("按请求推断的面板地址不对: %q", cmd.InstallCommand)
	}
}

func TestSubRelayCommandGeneratesMissingToken(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, store := newSubRelayTestDomain(t, cfg, "")
	row := store.put(SubRelay{Addr: "relay9.example.com", Mode: "direct", Port: 443, Status: "unknown"})
	r := subRelayTestRouter(d)

	w, env := subRelayCall(t, r, http.MethodGet,
		fmt.Sprintf("/admin-api/sub-relays/%d/command", row.ID), nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("取命令失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	var cmd struct {
		InstallCommand string `json:"install_command"`
		InstallToken   string `json:"install_token"`
	}
	subRelayData(t, env, &cmd)
	if len(cmd.InstallToken) != 40 {
		t.Fatalf("应现生成 40 位 token，实际 %q", cmd.InstallToken)
	}
	if !strings.Contains(cmd.InstallCommand, "?t="+cmd.InstallToken) {
		t.Errorf("命令里没有 token: %q", cmd.InstallCommand)
	}
	stored, _ := store.Get(context.Background(), row.ID)
	if stored.InstallToken != cmd.InstallToken {
		t.Errorf("token 未落库：库=%q 返回=%q", stored.InstallToken, cmd.InstallToken)
	}
}

func TestSubRelayDelete(t *testing.T) {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	d, store := newSubRelayTestDomain(t, cfg, "")
	row := store.put(SubRelay{Addr: "relay.example.com", Mode: "direct", Port: 443, Status: "unknown"})
	r := subRelayTestRouter(d)

	path := fmt.Sprintf("/admin-api/sub-relays/%d", row.ID)
	w, env := subRelayCall(t, r, http.MethodDelete, path, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("删除失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if strings.TrimSpace(string(env.Data)) != "null" {
		t.Errorf("删除的 data 应为 null，实际 %s", string(env.Data))
	}

	w, env = subRelayCall(t, r, http.MethodDelete, path, nil)
	if w.Code != http.StatusNotFound || env.Code != 404 {
		t.Fatalf("重复删除应 404，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
}

// ---- 探测 ----

func TestSubRelayProbeOnce(t *testing.T) {
	t.Run("200 且正文含 [404] → online", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/sub/__probe" {
				t.Errorf("探测路径 = %q", r.URL.Path)
			}
			if got := r.Header.Get("X-Relay-Key"); got != subRelayTestKey {
				t.Errorf("X-Relay-Key = %q，期望 %q", got, subRelayTestKey)
			}
			w.Header().Set("X-Relay-Config", "v9")
			_, _ = fmt.Fprint(w, "[404] 用户不存在")
		}))
		defer srv.Close()

		d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
		row := store.put(SubRelay{Addr: "127.0.0.1", Mode: "direct",
			Port: subRelayServerPort(t, srv.URL), Status: "unknown"})

		probe, err := d.ProbeOnce(context.Background(), row.ID)
		if err != nil {
			t.Fatalf("ProbeOnce 返回错误: %v", err)
		}
		if probe.Status != "online" || probe.ConfigVersion != "v9" || probe.Error != "" {
			t.Fatalf("探测结果不符: %+v", probe)
		}
		if probe.LatencyMS < 0 {
			t.Errorf("latency_ms 不应为负: %d", probe.LatencyMS)
		}
		stored, _ := store.Get(context.Background(), row.ID)
		if stored.Status != "online" || stored.ConfigVersion != "v9" || stored.LastError != "" {
			t.Errorf("落库结果不符: %+v", stored)
		}
		if stored.LastCheckAt == nil {
			t.Error("last_check_at 应被写入")
		}
	})

	t.Run("200 但正文无 [404] → offline", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, "nginx default page")
		}))
		defer srv.Close()

		d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
		row := store.put(SubRelay{Addr: "127.0.0.1", Mode: "direct",
			Port: subRelayServerPort(t, srv.URL), Status: "unknown"})

		probe, err := d.ProbeOnce(context.Background(), row.ID)
		if err != nil {
			t.Fatalf("ProbeOnce 返回错误: %v", err)
		}
		if probe.Status != "offline" || probe.Error == "" {
			t.Fatalf("应 offline + error，实际 %+v", probe)
		}
		stored, _ := store.Get(context.Background(), row.ID)
		if stored.Status != "offline" || stored.LastError == "" {
			t.Errorf("落库结果不符: %+v", stored)
		}
	})

	t.Run("连接失败 → offline + error", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("起临时监听失败: %v", err)
		}
		_, portStr, _ := net.SplitHostPort(ln.Addr().String())
		_ = ln.Close()
		port, _ := strconv.Atoi(portStr)

		d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
		row := store.put(SubRelay{Addr: "127.0.0.1", Mode: "direct", Port: port, Status: "unknown"})

		probe, err := d.ProbeOnce(context.Background(), row.ID)
		if err != nil {
			t.Fatalf("ProbeOnce 返回错误: %v", err)
		}
		if probe.Status != "offline" || probe.Error == "" {
			t.Fatalf("应 offline + error，实际 %+v", probe)
		}
		stored, _ := store.Get(context.Background(), row.ID)
		if stored.Status != "offline" || stored.LastError == "" || stored.LastCheckAt == nil {
			t.Errorf("落库结果不符: %+v", stored)
		}
	})

	t.Run("不存在的 id 返回 sql.ErrNoRows", func(t *testing.T) {
		d, _ := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
		if _, err := d.ProbeOnce(context.Background(), 999); !NoRows(err) {
			t.Fatalf("应返回 sql.ErrNoRows，实际 %v", err)
		}
	})
}

func TestSubRelayRecordHeartbeat(t *testing.T) {
	d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
	base := d.clock()
	tunnel := store.put(SubRelay{
		Addr:          "Sub.Qdian.Sbs",
		Mode:          subRelayModeTunnel,
		CertMode:      subRelayCertModeACME,
		Port:          3999,
		Status:        subRelayStatusOffline,
		ConfigVersion: "v1",
		LastError:     "timeout",
	})
	direct := store.put(SubRelay{
		Addr:     "relay.example.com",
		Mode:     subRelayModeDirect,
		CertMode: subRelayCertModeACME,
		Port:     443,
		Status:   subRelayStatusNew,
	})

	if err := d.RecordHeartbeat(context.Background(), "  SUB.QDIAN.SBS.  ", " v2 "); err != nil {
		t.Fatalf("记录心跳失败: %v", err)
	}
	stored, err := store.Get(context.Background(), tunnel.ID)
	if err != nil {
		t.Fatalf("读取心跳行失败: %v", err)
	}
	if stored.Status != subRelayStatusOnline || stored.ConfigVersion != "v2" || stored.LastError != "" {
		t.Fatalf("心跳应写回 online/v2 并清错误，实际 %+v", stored)
	}
	if stored.LastHeartbeatAt == nil || !stored.LastHeartbeatAt.Equal(base) ||
		stored.LastCheckAt == nil || !stored.LastCheckAt.Equal(base) {
		t.Fatalf("心跳/检查时间不符: heartbeat=%v check=%v", stored.LastHeartbeatAt, stored.LastCheckAt)
	}
	if got := len(store.updates); got != 1 {
		t.Fatalf("首次心跳应写库一次，实际 %d", got)
	}

	// direct 与未知地址即使带着心跳头，也不能被自动改成 online。
	if err := d.RecordHeartbeat(context.Background(), direct.Addr, "v2"); err != nil {
		t.Fatalf("direct 心跳应静默忽略: %v", err)
	}
	if err := d.RecordHeartbeat(context.Background(), "unknown.example.com", "v2"); err != nil {
		t.Fatalf("未知地址心跳应静默忽略: %v", err)
	}
	directAfter, _ := store.Get(context.Background(), direct.ID)
	if directAfter.Status != subRelayStatusNew || directAfter.LastHeartbeatAt != nil || len(store.updates) != 1 {
		t.Fatalf("direct 行被心跳改动: %+v updates=%d", directAfter, len(store.updates))
	}

	// 20 秒内同状态同版本不重复写库。
	d.now = func() time.Time { return base.Add(10 * time.Second) }
	if err := d.RecordHeartbeat(context.Background(), tunnel.Addr, "v2"); err != nil {
		t.Fatalf("节流心跳失败: %v", err)
	}
	if len(store.updates) != 1 {
		t.Fatalf("20 秒内同版本心跳不应写库，实际 %d 次", len(store.updates))
	}
	stored, _ = store.Get(context.Background(), tunnel.ID)
	if stored.LastHeartbeatAt == nil || !stored.LastHeartbeatAt.Equal(base) {
		t.Fatalf("节流不应刷新心跳时间: %v", stored.LastHeartbeatAt)
	}

	// 版本变化不受节流限制，应立即更新。
	if err := d.RecordHeartbeat(context.Background(), tunnel.Addr, "v3"); err != nil {
		t.Fatalf("版本变化心跳失败: %v", err)
	}
	if len(store.updates) != 2 {
		t.Fatalf("版本变化应立即写库，实际 %d 次", len(store.updates))
	}
	stored, _ = store.Get(context.Background(), tunnel.ID)
	if stored.ConfigVersion != "v3" || stored.LastHeartbeatAt == nil ||
		!stored.LastHeartbeatAt.Equal(base.Add(10*time.Second)) {
		t.Fatalf("版本变化心跳落库不对: %+v", stored)
	}

	// 满 20 秒后同版本恢复写库。
	d.now = func() time.Time { return base.Add(30 * time.Second) }
	if err := d.RecordHeartbeat(context.Background(), tunnel.Addr, "v3"); err != nil {
		t.Fatalf("续期心跳失败: %v", err)
	}
	if len(store.updates) != 3 {
		t.Fatalf("满 20 秒后应刷新心跳，实际 %d 次", len(store.updates))
	}
	stored, _ = store.Get(context.Background(), tunnel.ID)
	if stored.LastHeartbeatAt == nil || !stored.LastHeartbeatAt.Equal(base.Add(30*time.Second)) {
		t.Fatalf("续期心跳时间不对: %v", stored.LastHeartbeatAt)
	}
}

func TestSubRelayProbeHeartbeatBehavior(t *testing.T) {
	cases := []struct {
		name      string
		mode      string
		heartbeat time.Duration
		status    string
		wantCalls int
		wantState string
	}{
		{"tunnel 新鲜心跳跳过外网探测", subRelayModeTunnel, -119 * time.Second, subRelayStatusOffline, 0, subRelayStatusOnline},
		{"tunnel 心跳恰好过期恢复探测", subRelayModeTunnel, -120 * time.Second, subRelayStatusOnline, 1, subRelayStatusOffline},
		{"tunnel 未来心跳不视为新鲜", subRelayModeTunnel, time.Second, subRelayStatusOnline, 1, subRelayStatusOffline},
		{"direct 新鲜心跳仍走原探测", subRelayModeDirect, -time.Second, subRelayStatusOnline, 1, subRelayStatusOffline},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
			now := d.clock()
			beat := now.Add(tc.heartbeat)
			row := store.put(SubRelay{
				Addr:            "relay.example.com",
				Mode:            tc.mode,
				CertMode:        subRelayCertModeACME,
				Port:            443,
				Status:          tc.status,
				ConfigVersion:   "v2",
				LastHeartbeatAt: &beat,
			})
			calls := 0
			d.httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, fmt.Errorf("probe blocked by test transport")
			})}

			probe, err := d.ProbeOnce(context.Background(), row.ID)
			if err != nil {
				t.Fatalf("ProbeOnce 返回错误: %v", err)
			}
			if calls != tc.wantCalls {
				t.Fatalf("外网探测次数 = %d，期望 %d", calls, tc.wantCalls)
			}
			if probe.Status != tc.wantState || probe.ConfigVersion != "v2" {
				t.Fatalf("探测结果不符: %+v", probe)
			}
			stored, _ := store.Get(context.Background(), row.ID)
			if stored.LastCheckAt == nil || !stored.LastCheckAt.Equal(now) {
				t.Fatalf("本轮探测应写入 last_check_at: %v", stored.LastCheckAt)
			}
		})
	}
}

func TestSubRelayProbeSelfSignedTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Relay-Key"); got != subRelayTestKey {
			t.Errorf("X-Relay-Key = %q，期望 %q", got, subRelayTestKey)
		}
		w.Header().Set("X-Relay-Config", "v2")
		_, _ = fmt.Fprint(w, "[404] 用户不存在")
	}))
	defer srv.Close()
	port := subRelayServerPort(t, srv.URL)

	// 自定义 transport 把 relay.example.com 的请求定向到本地自签 TLS 服务；
	// Clone 后必须保留 DialContext，并只给本次 selfsigned 探测注入跳过校验。
	baseTransport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	baseClient := &http.Client{Transport: baseTransport, Timeout: 3 * time.Second}
	d, store := newSubRelayTestDomain(t, subRelayCfgWithKey(), "")
	d.httpClient = baseClient

	acmeRow := store.put(SubRelay{
		Addr: "relay.example.com", Mode: "direct", CertMode: subRelayCertModeACME,
		Port: port, Status: "unknown",
	})
	acmeProbe, err := d.ProbeOnce(context.Background(), acmeRow.ID)
	if err != nil {
		t.Fatalf("acme 探测返回错误: %v", err)
	}
	if acmeProbe.Status != subRelayStatusOffline {
		t.Fatalf("acme 行必须校验证书，应因自签证书失败而 offline，实际 %+v", acmeProbe)
	}

	selfRow := store.put(SubRelay{
		Addr: "relay.example.com", Mode: "direct", CertMode: subRelayCertModeSelfSigned,
		Port: port, Status: "unknown",
	})
	selfProbe, err := d.ProbeOnce(context.Background(), selfRow.ID)
	if err != nil {
		t.Fatalf("selfsigned 探测返回错误: %v", err)
	}
	if selfProbe.Status != subRelayStatusOnline || selfProbe.ConfigVersion != "v2" || selfProbe.Error != "" {
		t.Fatalf("selfsigned 行应跳过当次证书校验并 online，实际 %+v", selfProbe)
	}

	if d.httpClient != baseClient || baseTransport.TLSClientConfig != nil {
		t.Fatal("selfsigned 探测不得污染共享 client/transport 的 TLS 配置")
	}
	if baseClient.Timeout != 3*time.Second {
		t.Fatalf("共享 client 超时被修改: %v", baseClient.Timeout)
	}
}

func subRelayCfgWithKey() *fakeSubRelayCfg {
	cfg := newFakeSubRelayCfg()
	cfg.kv["sub_relay_key"] = subRelayTestKey
	return cfg
}

func subRelayServerPort(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析 httptest URL 失败: %v", err)
	}
	_, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("解析端口失败: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("端口不是数字: %v", err)
	}
	return port
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// ---- 安装脚本 ----

func TestSubRelayInstallScript(t *testing.T) {
	assets := subRelayRepoAssets(t)

	t.Run("直连 + 域名：替换全部占位符且 bash -n 通过", func(t *testing.T) {
		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		token := strings.Repeat("a", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "direct", Port: 8443,
			Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d：%s", w.Code, w.Body.String())
		}
		if ct := w.Header().Get("Content-Type"); ct != "text/x-shellscript; charset=utf-8" {
			t.Errorf("Content-Type = %q", ct)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q", cc)
		}
		script := w.Body.String()
		if strings.Contains(script, "{{") {
			t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
		}
		for _, want := range []string{
			"RELAY_KEY='" + subRelayTestKey + "'",
			"MODE='direct'",
			"LISTEN_PORT='8443'",
			"UPSTREAM='http://203.0.113.10:1919'",
			"DOMAIN='relay.example.com'",
			"PANEL_URL='https://panel.example.com'",
			"CONFIG_VERSION='v2'",
			"CERT_MODE='acme'",
			// 直连模式也替换隧道占位符，不留 {{}}：ws / 空 query。
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
			"server_name ${DOMAIN};",
			"X-Relay-Key",
			"return 404;",
			"certbot certonly --webroot -w /var/www/html -d \"$DOMAIN\"",
			"--deploy-hook 'nginx -s reload'",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("脚本缺少 %q", want)
			}
		}

		// 渲染后的脚本必须是合法 bash（占位符替换不能破坏语法）。
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("隧道 + 域名无证书：回退 ws，query 为空", func(t *testing.T) {
		// 强制标准证书布局（CERT_DIR 覆盖），标记路径指向不存在目录避免误判宝塔。
		noBT := filepath.Join(t.TempDir(), "no-bt")
		t.Setenv("BT_PANEL_MARKER", noBT)
		t.Setenv("BT_NGINX_MARKER", noBT)
		t.Setenv("CERT_DIR", t.TempDir())

		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		d.relayUpstreamHost = "panel.example.com"
		token := strings.Repeat("d", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "tunnel", Port: 443,
			Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		if strings.Contains(script, "{{") {
			t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
		}
		for _, want := range []string{
			"MODE='tunnel'",
			"TUNNEL_HOST='panel.example.com'",
			"TUNNEL_PORT='11919'",
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
			"-L tcp://127.0.0.1:9919/127.0.0.1:1919",
			"-F \"relay+${TUNNEL_SCHEME}://relay:${TUNNEL_SECRET}@${TUNNEL_HOST}:${TUNNEL_PORT}${TUNNEL_TLS_QUERY}\"",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("隧道脚本（无证书）缺少 %q", want)
			}
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("隧道 + 域名有面板证书：wss + ?secure=true", func(t *testing.T) {
		noBT := filepath.Join(t.TempDir(), "no-bt")
		t.Setenv("BT_PANEL_MARKER", noBT)
		t.Setenv("BT_NGINX_MARKER", noBT)
		certDir := t.TempDir()
		// 标准布局：<certDir>/<域名>.pem + <域名>.key，两个文件非空才算有证书。
		if err := os.WriteFile(filepath.Join(certDir, "panel.example.com.pem"), []byte("dummy-cert\n"), 0o600); err != nil {
			t.Fatalf("写测试证书失败: %v", err)
		}
		if err := os.WriteFile(filepath.Join(certDir, "panel.example.com.key"), []byte("dummy-key\n"), 0o600); err != nil {
			t.Fatalf("写测试私钥失败: %v", err)
		}
		t.Setenv("CERT_DIR", certDir)

		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		d.relayUpstreamHost = "panel.example.com"
		token := strings.Repeat("e", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "tunnel", Port: 443,
			Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		if strings.Contains(script, "{{") {
			t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
		}
		for _, want := range []string{
			"MODE='tunnel'",
			"TUNNEL_HOST='panel.example.com'",
			"TUNNEL_SCHEME='wss'",
			"TUNNEL_TLS_QUERY='?secure=true&serverName=panel.example.com&host=panel.example.com'",
			"-F \"relay+${TUNNEL_SCHEME}://relay:${TUNNEL_SECRET}@${TUNNEL_HOST}:${TUNNEL_PORT}${TUNNEL_TLS_QUERY}\"",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("隧道脚本（有证书）缺少 %q", want)
			}
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("隧道模式：gost unit + 本机 9919 上游", func(t *testing.T) {
		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		token := strings.Repeat("b", 40)
		store.put(SubRelay{ID: 1, Addr: "203.0.113.20", Mode: "tunnel", Port: 8081,
			Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		if strings.Contains(script, "{{") {
			t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
		}
		for _, want := range []string{
			"MODE='tunnel'",
			"UPSTREAM='http://127.0.0.1:9919'",
			"TUNNEL_HOST='203.0.113.10'",
			"TUNNEL_PORT='11919'",
			"TUNNEL_SECRET='" + subRelayTestKey + "'",
			// IP 主机没有域名证书 → 回退明文 ws，query 为空。
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
			"DOMAIN=''",
			"-L tcp://127.0.0.1:9919/127.0.0.1:1919",
			// 隧道必须带认证：服务端（面板侧 gost）要求 relay:<密钥>，不带就 401。
			"-F \"relay+${TUNNEL_SCHEME}://relay:${TUNNEL_SECRET}@${TUNNEL_HOST}:${TUNNEL_PORT}${TUNNEL_TLS_QUERY}\"",
			"node-bin/gost-linux-",
			"listen ${LISTEN_PORT};",
			"LISTEN_PORT='8081'",
			"sub-relay-gost.service",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("隧道脚本缺少 %q", want)
			}
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("CNIX 公网回连与面板 TLS 解耦", func(t *testing.T) {
		subRelaySetPanelCert(t, "panel.example.com")
		cfg := subRelayCfgWithKey()
		cfg.kv["sub_relay_tunnel_port"] = "11919"
		cfg.kv["sub_relay_tunnel_connect_host"] = "203.0.113.50"
		cfg.kv["sub_relay_tunnel_connect_port"] = "24443"
		cfg.kv["sub_relay_tunnel_origin_host"] = "origin-only.example.org"
		d, store := newSubRelayTestDomain(t, cfg, assets)
		d.relayUpstreamHost = "panel.example.com"
		token := strings.Repeat("f", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "tunnel", Port: 8443,
			CertMode: subRelayCertModeACME, Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		for _, want := range []string{
			"TUNNEL_HOST='203.0.113.50'",
			"TUNNEL_PORT='24443'",
			// 公网回连地址是 IP 也不能把面板 wss 降级成 ws。
			"TUNNEL_SCHEME='wss'",
			"TUNNEL_TLS_QUERY='?secure=true&serverName=panel.example.com&host=panel.example.com'",
			"-L tcp://127.0.0.1:9919/127.0.0.1:1919",
			"-F \"relay+${TUNNEL_SCHEME}://relay:${TUNNEL_SECRET}@${TUNNEL_HOST}:${TUNNEL_PORT}${TUNNEL_TLS_QUERY}\"",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("CNIX 隧道脚本缺少 %q", want)
			}
		}
		if strings.Contains(script, "origin-only.example.org") {
			t.Fatal("回源目标仅用于清单展示/复制，不应写入 gost 安装脚本")
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("CNIX 回连地址为 IPv6 时带方括号", func(t *testing.T) {
		for _, tc := range []struct {
			host string
			want string
		}{
			{"2001:db8::50", "[2001:db8::50]"},
			{"::ffff:203.0.113.50", "[::ffff:203.0.113.50]"},
		} {
			t.Run(tc.host, func(t *testing.T) {
				cfg := subRelayCfgWithKey()
				cfg.kv["sub_relay_tunnel_connect_host"] = tc.host
				cfg.kv["sub_relay_tunnel_connect_port"] = "24443"
				d, store := newSubRelayTestDomain(t, cfg, assets)
				d.relayUpstreamHost = "203.0.113.10"
				token := strings.Repeat("6", 40)
				store.put(SubRelay{ID: 1, Addr: "203.0.113.20", Mode: "tunnel", Port: 8081,
					Status: "unknown", InstallToken: token})
				r := subRelayTestRouter(d)

				w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
				if w.Code != http.StatusOK {
					t.Fatalf("脚本端点应 200，实际 %d", w.Code)
				}
				script := w.Body.String()
				for _, want := range []string{
					"TUNNEL_HOST='" + tc.want + "'",
					"TUNNEL_PORT='24443'",
					"-F \"relay+${TUNNEL_SCHEME}://relay:${TUNNEL_SECRET}@${TUNNEL_HOST}:${TUNNEL_PORT}${TUNNEL_TLS_QUERY}\"",
				} {
					if !strings.Contains(script, want) {
						t.Errorf("IPv6 回连脚本缺少 %q", want)
					}
				}
				subRelayAssertBashSyntax(t, script)
			})
		}
	})

	t.Run("旧配置回退：沿用面板主机与隧道端口", func(t *testing.T) {
		subRelaySetPanelCert(t, "panel.example.com")
		cfg := subRelayCfgWithKey()
		cfg.kv["sub_relay_tunnel_port"] = "22000"
		d, store := newSubRelayTestDomain(t, cfg, assets)
		d.relayUpstreamHost = "203.0.113.10"
		token := strings.Repeat("9", 40)
		store.put(SubRelay{ID: 1, Addr: "203.0.113.20", Mode: "tunnel", Port: 8081,
			Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		for _, want := range []string{
			"TUNNEL_HOST='203.0.113.10'",
			"TUNNEL_PORT='22000'",
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
			"CERT_MODE='acme'",
			`add_header X-Relay-Config "${CONFIG_VERSION}" always;`,
		} {
			if !strings.Contains(script, want) {
				t.Errorf("旧配置回退脚本缺少 %q", want)
			}
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("自签证书模板：生成校验、续期服务与实际端口", func(t *testing.T) {
		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		token := strings.Repeat("8", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "tunnel", Port: 3999,
			CertMode: subRelayCertModeSelfSigned, Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		if strings.Contains(script, "{{") {
			t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
		}
		for _, want := range []string{
			"CERT_MODE='selfsigned'",
			"SAFE_DOMAIN=",
			"/etc/ssl/sub-relay/${DOMAIN}",
			"openssl",
			"subjectAltName=DNS:${DOMAIN}",
			"fullchain.pem",
			"privkey.pem",
			"0600",
			"/usr/local/sbin/sub-relay-selfsigned-${SAFE_DOMAIN}.sh",
			"sub-relay-selfsigned-${SAFE_DOMAIN}.service",
			"sub-relay-selfsigned-${SAFE_DOMAIN}.timer",
			"Type=oneshot",
			"OnCalendar=daily",
			"Persistent=true",
			"enable --now",
			"-days 365",
			"-checkend",
			"nginx -t",
			"reload_nginx",
			"--resolve",
			"${DOMAIN}:${LISTEN_PORT}:127.0.0.1",
			"https://${DOMAIN}:${LISTEN_PORT}/api/sub/__probe",
			"listen ${LISTEN_PORT} ssl;",
			"listen [::]:${LISTEN_PORT} ssl;",
			`fallback_url="https://github.com/go-gost/gost/releases/download/v3.3.3/gost_3.3.3_linux_${GOST_ARCH}.tar.gz"`,
			"复用已安装的 gost 3.3.3",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("自签证书脚本缺少 %q", want)
			}
		}
		if strings.Contains(script, "listen 443 ssl;") {
			t.Fatal("域名 TLS 配置不应再硬编码 443")
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("ACME 域名证书使用实际 LISTEN_PORT", func(t *testing.T) {
		subRelaySetPanelCert(t, "panel.example.com")
		cfg := subRelayCfgWithKey()
		d, store := newSubRelayTestDomain(t, cfg, assets)
		token := strings.Repeat("7", 40)
		store.put(SubRelay{ID: 1, Addr: "relay.example.com", Mode: "tunnel", Port: 8443,
			CertMode: subRelayCertModeACME, Status: "unknown", InstallToken: token})
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
		if w.Code != http.StatusOK {
			t.Fatalf("脚本端点应 200，实际 %d", w.Code)
		}
		script := w.Body.String()
		for _, want := range []string{
			"listen ${LISTEN_PORT} ssl;",
			"https://${DOMAIN}:${LISTEN_PORT}/api/sub/__probe",
			"install -d -m 0755 /var/www/html",
			"certbot certonly --webroot -w /var/www/html -d \"$DOMAIN\"",
			"--deploy-hook 'nginx -s reload'",
			"cleanup_selfsigned_renewal",
			"systemctl disable --now \"sub-relay-selfsigned-${SAFE_DOMAIN}.timer\"",
			"rm -f \"$SELF_SIGNED_TIMER\" \"$SELF_SIGNED_SERVICE\" \"$SELF_SIGNED_SCRIPT\"",
			"systemctl enable --now certbot.timer",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("ACME 实际端口脚本缺少 %q", want)
			}
		}
		readyFlow := "if [ -s \"${CERT_DIR}/fullchain.pem\" ] && [ -s \"${CERT_DIR}/privkey.pem\" ]; then\n" +
			"      cleanup_selfsigned_renewal\n" +
			"      ensure_acme_renewal\n" +
			"      write_conf_tls"
		if !strings.Contains(script, readyFlow) {
			t.Fatal("ACME 证书就绪后必须先清理旧自签续期、确认 certbot.timer，再切换 TLS 配置")
		}
		if strings.Contains(script, "certbot --nginx") {
			t.Fatal("ACME 应使用 webroot 签发，不能改用会修改托管配置的 nginx 插件")
		}
		if strings.Contains(script, "listen 443 ssl;") {
			t.Fatal("ACME 域名 TLS 配置不应再硬编码 443")
		}
		subRelayAssertBashSyntax(t, script)
	})

	t.Run("错 token 404 且正文是纯文本", func(t *testing.T) {
		d, _ := newSubRelayTestDomain(t, subRelayCfgWithKey(), assets)
		r := subRelayTestRouter(d)

		w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t=nope")
		if w.Code != http.StatusNotFound {
			t.Fatalf("错 token 应 404，实际 %d", w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Errorf("Content-Type = %q", ct)
		}
		if body := w.Body.String(); body != "[404] not found" {
			t.Errorf("正文 = %q", body)
		}

		w = subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh")
		if w.Code != http.StatusNotFound {
			t.Errorf("无 token 应 404，实际 %d", w.Code)
		}
	})
}

func subRelayFirstPlaceholder(script string) string {
	if i := strings.Index(script, "{{"); i >= 0 {
		if j := strings.Index(script[i:], "}}"); j >= 0 {
			return script[i : i+j+2]
		}
		return script[i:]
	}
	return ""
}

func subRelayAssertBashSyntax(t *testing.T, script string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Log("未找到 bash，跳过 bash -n")
		return
	}
	path := filepath.Join(t.TempDir(), "sub-relay-install.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("写临时脚本失败: %v", err)
	}
	cmd := exec.Command(bash, "-n", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("渲染后的脚本 bash -n 失败: %v\n%s", err, out)
	}
}
