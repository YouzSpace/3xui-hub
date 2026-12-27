package admin

// 订阅分发管理端 B2 的单测：不连数据库。
//
// 覆盖：
//   - 设置 GET 的 6 个缺省值 + PUT 校验（非法 listen / 非法开关 / 非法地址 / 非法端口）；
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
	row.ID = id
	row.CreatedAt = &now
	row.UpdatedAt = &now
	cp := row
	f.rows[id] = &cp
	return id, nil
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
		"sub_relay_enabled":     "0",
		"sub_panel_enabled":     "1",
		"sub_public_url":        "",
		"sub_relay_key":         subRelayTestKey,
		"sub_relay_listen":      "0.0.0.0:1919",
		"sub_relay_tunnel_port": "11919",
	}
	if len(data) != len(want) {
		t.Fatalf("设置应返回 6 个键，实际 %d: %v", len(data), data)
	}
	for k, v := range want {
		if got, _ := data[k].(string); got != v {
			t.Errorf("%s = %q，期望 %q", k, got, v)
		}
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
		"sub_relay_enabled":     true,
		"sub_panel_enabled":     0,
		"sub_public_url":        "https://sub.example.com",
		"sub_relay_key":         "newkey12345678",
		"sub_relay_listen":      "127.0.0.1:11919",
		"sub_relay_tunnel_port": "12000",
		"unknown_key":           "ignored",
	}
	w, env := subRelayCall(t, r, http.MethodPut, "/admin-api/sub-relay-settings", body)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("保存设置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}

	wantStored := map[string]string{
		"sub_relay_enabled":     "1",
		"sub_panel_enabled":     "0",
		"sub_public_url":        "https://sub.example.com",
		"sub_relay_key":         "newkey12345678",
		"sub_relay_listen":      "127.0.0.1:11919",
		"sub_relay_tunnel_port": "12000",
	}
	for k, v := range wantStored {
		if got := cfg.get(k); got != v {
			t.Errorf("落库 %s = %q，期望 %q", k, got, v)
		}
	}
	if got := cfg.get("unknown_key"); got != "" {
		t.Errorf("白名单外的键不应落库，unknown_key = %q", got)
	}

	// 保存后返回的是回读值，且 Reload 让缓存立即生效。
	var data map[string]any
	subRelayData(t, env, &data)
	if got, _ := data["sub_relay_listen"].(string); got != "127.0.0.1:11919" {
		t.Errorf("响应里的 listen = %q", got)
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

	// 命令串可直接复制执行：地址来自 PanelURL，token 与列表里一致。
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
	wantCmd := "curl -fsSL https://panel.example.com/sub-relay/install.sh?t=" + created.InstallToken + " | sudo bash"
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
			Port          int     `json:"port"`
			Note          string  `json:"note"`
			Status        string  `json:"status"`
			ConfigVersion string  `json:"config_version"`
			LastCheckAt   *string `json:"last_check_at"`
			LastError     string  `json:"last_error"`
		} `json:"items"`
	}
	subRelayData(t, env, &list)
	if len(list.Items) != 1 {
		t.Fatalf("列表应有 1 行，实际 %d", len(list.Items))
	}
	item := list.Items[0]
	if item.Addr != "relay1.example.com" || item.Mode != "direct" || item.Port != 8443 ||
		item.Note != "香港" || item.Status != "unknown" || item.LastCheckAt != nil || item.LastError != "" {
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
		{"addr": ""},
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
	if !strings.HasPrefix(cmd.InstallCommand, "curl -fsSL https://panel.local:8080/sub-relay/install.sh?t=") {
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
			"CONFIG_VERSION='v1'",
			// 直连模式也替换隧道占位符，不留 {{}}：ws / 空 query。
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
			"server_name ${DOMAIN};",
			"X-Relay-Key",
			"return 404;",
			"certbot --nginx -d \"$DOMAIN\"",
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
			"TUNNEL_SCHEME='ws'",
			"TUNNEL_TLS_QUERY=''",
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
			"TUNNEL_TLS_QUERY='?secure=true'",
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
