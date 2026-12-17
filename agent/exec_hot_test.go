package main

import (
	"encoding/json"
	"errors"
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

// TestRunRmuPlainSuccessDoesNotReload 普通协议 rmu 成功时不应触发 rmi/adi 或重启。
func TestRunRmuPlainSuccessDoesNotReload(t *testing.T) {
	dir := t.TempDir()
	oldAPI := xrayAPI
	oldRestart := restartKernel
	defer func() {
		xrayAPI = oldAPI
		restartKernel = oldRestart
	}()
	restarted := 0
	restartKernel = func(Paths) { restarted++ }
	var calls []string
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		calls = append(calls, args[0])
		return "processing inbound: vless-443 ... Removed 1 user(s) in total.", nil
	}
	payload, _ := json.Marshal(map[string]any{
		"tag":    "vless-443",
		"emails": []string{"ch_user_7"},
	})
	res := runRmu(Paths{Config: filepath.Join(dir, "config.json"), Tmp: dir}, Command{
		ID: 9, Action: "rmu", Payload: payload,
	})
	if !res.Success {
		t.Fatalf("普通 rmu 应成功: %s", res.Output)
	}
	if len(calls) != 1 || calls[0] != "rmu" {
		t.Fatalf("不该触发热移除，调用 = %v", calls)
	}
	if restarted != 0 {
		t.Fatalf("普通协议 rmu 不应重启内核，重启次数 = %d", restarted)
	}
}

// TestRunRmuFailedOutputIsNotSuccess 退出码 0 但输出 failed 时必须判失败。
func TestRunRmuFailedOutputIsNotSuccess(t *testing.T) {
	dir := t.TempDir()
	oldAPI := xrayAPI
	defer func() { xrayAPI = oldAPI }()
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		return "processing inbound: vless-443 failed to build config", nil
	}
	payload, _ := json.Marshal(map[string]any{
		"tag":    "vless-443",
		"emails": []string{"ch_user_7"},
	})
	res := runRmu(Paths{Config: filepath.Join(dir, "config.json"), Tmp: dir}, Command{
		ID: 10, Action: "rmu", Payload: payload,
	})
	if res.Success {
		t.Fatalf("输出 failed 不得假成功: %s", res.Output)
	}
}

// TestRunRmuHysteriaHotRemove hysteria 的 rmu 不支持时，应按 config.json 全量
// 入站热移除目标 email，同时保留其他用户和无 email 的中转凭据。
func TestRunRmuHysteriaHotRemove(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	raw := []byte(`{
		"inbounds":[{
			"tag":"hy2","protocol":"hysteria","port":8443,
			"settings":{"version":2,"clients":[
				{"email":"ch_user_7","auth":"target"},
				{"email":"ch_user_8","auth":"other"},
				{"auth":"relay-without-email"}
			]}
		}]
	}`)
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatalf("写测试配置失败: %v", err)
	}

	oldAPI := xrayAPI
	oldRestart := restartKernel
	defer func() {
		xrayAPI = oldAPI
		restartKernel = oldRestart
	}()
	restarted := 0
	restartKernel = func(Paths) { restarted++ }
	var calls []string
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "rmu":
			return "processing inbound: hy2 unsupported inbound type Removed 0 user(s) in total.", nil
		case "rmi":
			return "removing: hy2", nil
		case "adi":
			assertHotRemovePayload(t, args[len(args)-1])
			return "adding: hy2", nil
		default:
			return "", errors.New("unexpected xray api action: " + args[0])
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"tag":    "hy2",
		"emails": []string{"ch_user_7"},
	})
	res := runRmu(Paths{Config: configPath, Tmp: dir}, Command{
		ID: 11, Action: "rmu", Payload: payload,
	})
	if !res.Success {
		t.Fatalf("hysteria 热移除应成功: %s", res.Output)
	}
	wantCalls := []string{"rmu", "rmi", "adi"}
	if len(calls) != len(wantCalls) {
		t.Fatalf("调用序列 = %v, 期望 %v", calls, wantCalls)
	}
	for i := range wantCalls {
		if calls[i] != wantCalls[i] {
			t.Fatalf("调用序列 = %v, 期望 %v", calls, wantCalls)
		}
	}
	if restarted != 0 {
		t.Fatalf("成功热移除不应重启内核，重启次数 = %d", restarted)
	}
}

func assertHotRemovePayload(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 adi 载荷失败: %v", err)
	}
	var payload struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Protocol string `json:"protocol"`
			Port     int    `json:"port"`
			Settings struct {
				Version int              `json:"version"`
				Clients []map[string]any `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("解析 adi 载荷失败: %v", err)
	}
	if len(payload.Inbounds) != 1 {
		t.Fatalf("adi 应只替换一个入站，实际 %d", len(payload.Inbounds))
	}
	ib := payload.Inbounds[0]
	if ib.Tag != "hy2" || ib.Protocol != "hysteria" || ib.Port != 8443 || ib.Settings.Version != 2 {
		t.Fatalf("热替换应保留完整入站配置，实际: %+v", ib)
	}
	if len(ib.Settings.Clients) != 2 {
		t.Fatalf("应保留其他用户和中转凭据共 2 个，实际: %+v", ib.Settings.Clients)
	}
	got := map[string]bool{}
	for _, client := range ib.Settings.Clients {
		if email, ok := client["email"].(string); ok {
			got[email] = true
		}
		if auth, _ := client["auth"].(string); auth == "relay-without-email" {
			got["relay-without-email"] = true
		}
	}
	if got["ch_user_7"] || !got["ch_user_8"] || !got["relay-without-email"] {
		t.Fatalf("client 集合不正确: %+v", ib.Settings.Clients)
	}
}

// TestRunRmuHysteriaHotRemoveAlreadyAbsent 配置中已无目标 email 时仍执行热替换，
// 清理可能残留的运行态 client，并保持幂等。
func TestRunRmuHysteriaHotRemoveAlreadyAbsent(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	raw := []byte(`{"inbounds":[{"tag":"hy2","protocol":"hysteria","port":8443,
		"settings":{"version":2,"clients":[
			{"email":"ch_user_8","auth":"other"},{"auth":"relay"}
		]}}]}`)
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatalf("写测试配置失败: %v", err)
	}

	oldAPI := xrayAPI
	oldRestart := restartKernel
	defer func() {
		xrayAPI = oldAPI
		restartKernel = oldRestart
	}()
	restartKernel = func(Paths) { t.Fatal("幂等热移除不应重启内核") }
	var calls []string
	xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
		calls = append(calls, args[0])
		switch args[0] {
		case "rmu":
			return "unsupported inbound type Removed 0 user(s)", nil
		case "adi":
			assertHotRemovePayloadKeep(t, args[len(args)-1], "ch_user_8", "relay")
			return "adding: hy2", nil
		default:
			return "", nil
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"tag":    "hy2",
		"emails": []string{"ch_user_7"},
	})
	res := runRmu(Paths{Config: configPath, Tmp: dir}, Command{
		ID: 12, Action: "rmu", Payload: payload,
	})
	if !res.Success {
		t.Fatalf("幂等热移除应成功: %s", res.Output)
	}
	if len(calls) != 3 {
		t.Fatalf("配置已无目标时仍应执行 rmu/rmi/adi 收敛运行态，调用 = %v", calls)
	}
}

func assertHotRemovePayloadKeep(t *testing.T, path string, wantEmails ...string) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 adi 载荷失败: %v", err)
	}
	var payload struct {
		Inbounds []struct {
			Settings struct {
				Clients []map[string]any `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("解析 adi 载荷失败: %v", err)
	}
	if len(payload.Inbounds) != 1 {
		t.Fatalf("adi 应只替换一个入站，实际 %d", len(payload.Inbounds))
	}
	clients := payload.Inbounds[0].Settings.Clients
	if len(clients) != len(wantEmails) {
		t.Fatalf("client 数量 = %d, 期望 %d: %+v", len(clients), len(wantEmails), clients)
	}
	for _, want := range wantEmails {
		found := false
		for _, client := range clients {
			email, _ := client["email"].(string)
			auth, _ := client["auth"].(string)
			if email == want || auth == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("应保留 client %q，实际: %+v", want, clients)
		}
	}
}

func TestRunRmuHysteriaHotRemoveFailures(t *testing.T) {
	tests := []struct {
		name        string
		config      string
		api         func(args []string) (string, error)
		wantCalls   int
		wantRestart int
	}{
		{
			name:   "配置损坏",
			config: `{bad`,
			api: func(args []string) (string, error) {
				return "unsupported inbound type Removed 0 user(s)", nil
			},
			wantCalls: 1,
		},
		{
			name:   "缺少入站",
			config: `{"inbounds":[{"tag":"other","settings":{"clients":[]}}]}`,
			api: func(args []string) (string, error) {
				return "unsupported inbound type Removed 0 user(s)", nil
			},
			wantCalls: 1,
		},
		{
			name:   "rmi 失败",
			config: `{"inbounds":[{"tag":"hy2","settings":{"clients":[{"email":"ch_user_7","auth":"x"}]}}]}`,
			api: func(args []string) (string, error) {
				switch args[0] {
				case "rmu":
					return "unsupported inbound type Removed 0 user(s)", nil
				case "rmi":
					return "rmi failed", errors.New("exit status 1")
				}
				return "", nil
			},
			wantCalls:   2,
			wantRestart: 1,
		},
		{
			name:   "adi 失败",
			config: `{"inbounds":[{"tag":"hy2","settings":{"clients":[{"email":"ch_user_7","auth":"x"}]}}]}`,
			api: func(args []string) (string, error) {
				switch args[0] {
				case "rmu":
					return "unsupported inbound type Removed 0 user(s)", nil
				case "rmi":
					return "removing: hy2", nil
				case "adi":
					return "adding failed", nil
				}
				return "", nil
			},
			wantCalls:   3,
			wantRestart: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			if err := os.WriteFile(configPath, []byte(tc.config), 0o600); err != nil {
				t.Fatalf("写测试配置失败: %v", err)
			}
			oldAPI := xrayAPI
			oldRestart := restartKernel
			defer func() {
				xrayAPI = oldAPI
				restartKernel = oldRestart
			}()
			restarted := 0
			restartKernel = func(Paths) { restarted++ }
			calls := 0
			xrayAPI = func(p Paths, timeout time.Duration, args ...string) (string, error) {
				calls++
				return tc.api(args)
			}
			payload, _ := json.Marshal(map[string]any{
				"tag":    "hy2",
				"emails": []string{"ch_user_7"},
			})
			res := runRmu(Paths{Config: configPath, Tmp: dir}, Command{
				ID: 13, Action: "rmu", Payload: payload,
			})
			if res.Success {
				t.Fatalf("失败场景不得返回成功: %s", res.Output)
			}
			if calls != tc.wantCalls {
				t.Fatalf("xray 调用次数 = %d, 期望 %d", calls, tc.wantCalls)
			}
			if restarted != tc.wantRestart {
				t.Fatalf("重启次数 = %d, 期望 %d", restarted, tc.wantRestart)
			}
		})
	}
}
