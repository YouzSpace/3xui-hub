package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestSubRelayInstallAutomatesCNIXHealthAndDNS01(t *testing.T) {
	assets := subRelayRepoAssets(t)
	subRelaySetPanelCert(t, "panel.example.com")
	cfg := subRelayCfgWithKey()
	cfg.kv["sub_relay_tunnel_port"] = "11919"
	cfg.kv["sub_relay_tunnel_connect_host"] = "203.0.113.50"
	cfg.kv["sub_relay_tunnel_connect_port"] = "26162"
	d, store := newSubRelayTestDomain(t, cfg, assets)
	d.relayUpstreamHost = "panel.example.com"
	token := strings.Repeat("c", 40)
	store.put(SubRelay{
		ID: 1, Addr: "relay.example.com", Mode: subRelayModeTunnel, Port: 3999,
		CertMode: subRelayCertModeACME, Status: subRelayStatusNew, InstallToken: token,
	})
	r := subRelayTestRouter(d)

	w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
	if w.Code != http.StatusOK {
		t.Fatalf("脚本端点应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	script := w.Body.String()
	if strings.Contains(script, "{{") {
		t.Fatalf("仍有未替换的占位符: %s", subRelayFirstPlaceholder(script))
	}

	for _, want := range []string{
		"RELAY_ADDR='relay.example.com'",
		`proxy_set_header X-Relay-Host "${RELAY_ADDR}";`,
		"HEALTH_SCRIPT=\"/usr/local/sbin/sub-relay-health-${SAFE_ADDR}.sh\"",
		"HEALTH_SERVICE=\"/etc/systemd/system/sub-relay-health-${SAFE_ADDR}.service\"",
		"HEALTH_TIMER=\"/etc/systemd/system/sub-relay-health-${SAFE_ADDR}.timer\"",
		"DNS_CF_TOKEN=''",
		"DNS_CREDENTIALS_FILE='/etc/letsencrypt/cloudflare-sub.ini'",
		"materialize_dns_token",
		"printf 'dns_cloudflare_api_token = %s\\n' \"$DNS_CF_TOKEN\"",
		"chmod 0600 \"$tmp\"",
		"cleanup_health_timer",
		"setup_health_timer",
		"OnUnitActiveSec=30s",
		"sub-relay-health-${SAFE_ADDR}.timer",
		`if [ "$MODE" = 'tunnel' ]; then` + "\n  setup_health_timer",
		`grep -Fq '[404]' "$BODY_FILE"`,
		"--resolve",
		"/etc/letsencrypt/cloudflare-sub.ini",
		"/etc/letsencrypt/cloudflare-sub-relay.ini",
		"certbot certonly",
		"--dns-cloudflare",
		"--dns-cloudflare-credentials \"$ACME_DNS_CREDENTIALS\"",
		"--dns-cloudflare-propagation-seconds 30",
		`--cert-name "$DOMAIN"`,
		"--deploy-hook 'nginx -s reload'",
		"certbot.timer",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("自动化安装脚本缺少 %q", want)
		}
	}

	subRelayAssertBashSyntax(t, script)
	healthStart := strings.Index(script, "write_health_check_script() {")
	if healthStart < 0 {
		t.Fatal("脚本缺少 write_health_check_script")
	}
	subRelayAssertBashSyntax(t, extractSubRelayHeredoc(t, script[healthStart:], "SCRIPT"))
}

func TestSubRelayInstallDirectKeepsLegacyProbeAndCleansStaleCNIX(t *testing.T) {
	assets := subRelayRepoAssets(t)
	cfg := subRelayCfgWithKey()
	d, store := newSubRelayTestDomain(t, cfg, assets)
	token := strings.Repeat("e", 40)
	store.put(SubRelay{
		ID: 1, Addr: "203.0.113.20", Mode: subRelayModeDirect, Port: 8081,
		CertMode: subRelayCertModeACME, Status: subRelayStatusNew, InstallToken: token,
	})
	r := subRelayTestRouter(d)

	w := subRelayRawCall(t, r, http.MethodGet, "/sub-relay/install.sh?t="+token)
	if w.Code != http.StatusOK {
		t.Fatalf("脚本端点应 200，实际 %d", w.Code)
	}
	script := w.Body.String()
	if !strings.Contains(script, "MODE='direct'") {
		t.Fatal("直连脚本模式应为 direct")
	}
	if !strings.Contains(script, "RELAY_ADDR='203.0.113.20'") {
		t.Fatal("直连脚本也应固定 RELAY_ADDR")
	}
	if !strings.Contains(script, "直连模式保持旧行为：不走 CNIX 健康 timer，只做一次安装末尾自检") {
		t.Fatal("直连脚本应明确保留旧自检逻辑")
	}
	if !strings.Contains(script, "if [ \"$MODE\" != 'tunnel' ]; then\n  cleanup_health_timer\n  cleanup_gost_service\nfi") {
		t.Fatal("直连脚本应先停用旧 CNIX 健康检查与 gost 客户端")
	}
	if strings.Contains(script, "if [ \"$MODE\" = 'direct' ]; then\n  setup_health_timer") {
		t.Fatal("直连模式不得启用 CNIX 健康 timer")
	}
	subRelayAssertBashSyntax(t, script)
}

func TestSubRelayInstallBaseFromForwardedRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9919/sub-relay/install.sh", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "sub.qdian.sbs")
	req.Header.Set("X-Forwarded-Port", "3999")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	if got := subRelayInstallBaseFromRequest(c); got != "https://sub.qdian.sbs:3999" {
		t.Fatalf("隧道安装脚本公网基址不对: %q", got)
	}
	if got := subRelayInstallBaseFromRow(&SubRelay{Addr: "sub.qdian.sbs", Port: 3999}); got != "https://sub.qdian.sbs:3999" {
		t.Fatalf("前置机命令基址不对: %q", got)
	}
}

func extractSubRelayHeredoc(t *testing.T, script, delimiter string) string {
	t.Helper()
	startMarker := "cat <<'" + delimiter + "'\n"
	start := strings.Index(script, startMarker)
	if start < 0 {
		t.Fatalf("脚本缺少 heredoc %s", delimiter)
	}
	rest := script[start+len(startMarker):]
	end := strings.Index(rest, "\n"+delimiter+"\n")
	if end < 0 {
		t.Fatalf("脚本 heredoc %s 未闭合", delimiter)
	}
	return rest[:end]
}
