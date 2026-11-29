package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMergeInboundClients 同 email 替换、新 email 追加，其余用户不动。
func TestMergeInboundClients(t *testing.T) {
	inbound := map[string]any{
		"settings": map[string]any{
			"clients": []any{
				map[string]any{"email": "a", "auth": "old-a"},
				map[string]any{"email": "b", "auth": "b"},
			},
		},
	}
	mergeInboundClients(inbound, []map[string]any{
		{"email": "a", "auth": "new-a"},
		{"email": "c", "auth": "c"},
	})

	clients := inbound["settings"].(map[string]any)["clients"].([]any)
	if len(clients) != 3 {
		t.Fatalf("client 数 = %d, 期望 3", len(clients))
	}
	got := map[string]string{}
	for _, item := range clients {
		m := item.(map[string]any)
		got[m["email"].(string)] = m["auth"].(string)
	}
	if got["a"] != "new-a" {
		t.Fatalf("同 email 应被替换成 new-a，实际 %q", got["a"])
	}
	if got["b"] != "b" || got["c"] != "c" {
		t.Fatalf("已有用户应保留、新用户应追加: %+v", got)
	}
}

// TestFindInbound 按 tag 找入站；找不到返回 nil。
func TestFindInbound(t *testing.T) {
	cfg := map[string]any{"inbounds": []any{
		map[string]any{"tag": "v1", "protocol": "vless"},
		map[string]any{"tag": "hy2", "protocol": "hysteria"},
	}}
	if ib := findInbound(cfg, "hy2"); ib == nil || ib["protocol"] != "hysteria" {
		t.Fatalf("应找到 hy2 入站: %+v", ib)
	}
	if ib := findInbound(cfg, "nope"); ib != nil {
		t.Fatalf("不存在的 tag 应为 nil: %+v", ib)
	}
}

// TestRunAduHotReloadOnUnsupported hysteria 的 adu 回 unsupported inbound type 时，
// agent 不能记成功，而应 rmi + adi 整条入站热替换。
func TestRunAduHotReloadOnUnsupported(t *testing.T) {
	dir := t.TempDir()
	cfg := map[string]any{"inbounds": []any{
		map[string]any{
			"tag": "hy2", "protocol": "hysteria", "port": 8081,
			"settings": map[string]any{"clients": []any{
				map[string]any{"email": "old", "auth": "x"},
			}},
		},
	}}
	raw, _ := json.Marshal(cfg)
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatalf("写测试配置失败: %v", err)
	}

	old := xrayAPI
	defer func() { xrayAPI = old }()
	var calls []string
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "adu":
			return "processing inbound: hy2 unsupported inbound type Added 0 user(s) in total.", nil
		case "rmi":
			return "removing: hy2", nil
		case "adi":
			return "adding: hy2", nil
		}
		return "", nil
	}

	payload, _ := json.Marshal(map[string]any{"inbounds": []any{
		map[string]any{
			"tag": "hy2", "protocol": "hysteria", "port": 8081,
			"settings": map[string]any{"clients": []any{
				map[string]any{"email": "new", "auth": "y"},
			}},
		},
	}})
	res := runAdu(Paths{Config: configPath, Tmp: dir}, Command{ID: 7, Action: "adu", Payload: payload})
	if !res.Success {
		t.Fatalf("热替换应成功，实际失败: %s", res.Output)
	}
	if len(calls) != 3 || calls[0] != "adu" || calls[1] != "rmi" || calls[2] != "adi" {
		t.Fatalf("调用序列 = %v, 期望 [adu rmi adi]", calls)
	}
}

// TestRunAduPlainSuccessDoesNotReload 普通 vless adu 成功时不应触发 rmi/adi。
func TestRunAduPlainSuccessDoesNotReload(t *testing.T) {
	dir := t.TempDir()
	old := xrayAPI
	defer func() { xrayAPI = old }()
	var calls []string
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		calls = append(calls, args[0])
		return "processing inbound: vless-443 ... Added 1 user(s) in total.", nil
	}
	payload, _ := json.Marshal(map[string]any{"inbounds": []any{
		map[string]any{"tag": "vless-443", "protocol": "vless", "port": 443},
	}})
	res := runAdu(Paths{Config: filepath.Join(dir, "config.json"), Tmp: dir}, Command{ID: 8, Action: "adu", Payload: payload})
	if !res.Success {
		t.Fatalf("普通 adu 应成功: %s", res.Output)
	}
	if len(calls) != 1 || calls[0] != "adu" {
		t.Fatalf("不该触发热替换，调用 = %v", calls)
	}
}
