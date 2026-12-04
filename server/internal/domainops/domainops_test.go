package domainops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidDomain(t *testing.T) {
	cases := []struct {
		domain string
		want   bool
	}{
		{"example.com", true},
		{"a.io", true},
		{"sub.example.co.uk", true},
		{"my-host.example.com", true},
		{"x", true},
		{"", false},
		{"-bad.example", false},
		{"bad-.example", false},
		{"bad..example", false},
		{"UPPER.example", false},
		{"has space.example", false},
		{"semi;colon.example", false},
		{"brace{}.example", false},
		{"line\nbreak.example", false},
		{"trailing.example.", false},
		{"_underscore.example", false},
	}
	for _, c := range cases {
		if got := ValidDomain(c.domain); got != c.want {
			t.Errorf("ValidDomain(%q) = %v, want %v", c.domain, got, c.want)
		}
	}

	label63 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // 63
	long := label63 + "." + label63 + "." + label63 + "." + label63 + ".abc"     // 63*4+4 dots+3 = 259
	if len(long) <= 253 {
		t.Fatalf("test fixture too short: %d", len(long))
	}
	if ValidDomain(long) {
		t.Errorf("ValidDomain: %d-char domain accepted, want rejected", len(long))
	}
}

func TestDetectStandard(t *testing.T) {
	root := t.TempDir()
	env := detect(filepath.Join(root, "no-panel"), filepath.Join(root, "no-nginx"))
	if env.Kind != KindStandard {
		t.Fatalf("Kind = %q, want %q", env.Kind, KindStandard)
	}
	if env.ConfDir != "/etc/nginx/conf.d" {
		t.Errorf("ConfDir = %q", env.ConfDir)
	}
	if env.CertDir != "/etc/nginx/ssl" {
		t.Errorf("CertDir = %q", env.CertDir)
	}
}

func TestDetectBTByPanelMarker(t *testing.T) {
	root := t.TempDir()
	panel := filepath.Join(root, "panel")
	if err := os.MkdirAll(panel, 0o755); err != nil {
		t.Fatal(err)
	}
	env := detect(panel, filepath.Join(root, "nginx-absent"))
	if env.Kind != KindBT {
		t.Fatalf("Kind = %q, want %q", env.Kind, KindBT)
	}
	if env.ConfDir != "/www/server/panel/vhost/nginx" {
		t.Errorf("ConfDir = %q", env.ConfDir)
	}
	if env.CertDir != "/www/server/panel/vhost/cert" {
		t.Errorf("CertDir = %q", env.CertDir)
	}
}

func TestDetectBTByNginxMarker(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "nginx")
	if err := os.MkdirAll(nginx, 0o755); err != nil {
		t.Fatal(err)
	}
	env := detect(filepath.Join(root, "panel-absent"), nginx)
	if env.Kind != KindBT {
		t.Fatalf("Kind = %q, want %q", env.Kind, KindBT)
	}
}

func TestCertFilesStandard(t *testing.T) {
	env := Environment{Kind: KindStandard, CertDir: "/etc/nginx/ssl"}
	full, key := env.CertFiles("example.com")
	if full != "/etc/nginx/ssl/example.com.pem" {
		t.Errorf("fullchain = %q", full)
	}
	if key != "/etc/nginx/ssl/example.com.key" {
		t.Errorf("key = %q", key)
	}
}

func TestCertFilesBT(t *testing.T) {
	env := Environment{Kind: KindBT, CertDir: "/www/server/panel/vhost/cert"}
	full, key := env.CertFiles("example.com")
	if full != "/www/server/panel/vhost/cert/example.com/fullchain.pem" {
		t.Errorf("fullchain = %q", full)
	}
	if key != "/www/server/panel/vhost/cert/example.com/privkey.pem" {
		t.Errorf("key = %q", key)
	}
}

func TestPanelPort(t *testing.T) {
	cases := []struct {
		name       string
		listenAddr string
		want       int
	}{
		{"未设置", "", DefaultPanelPort},
		{"回环 host:port", "127.0.0.1:9090", 9090},
		{"仅端口冒号形式", ":9000", 9000},
		{"ipv6 回环", "[::1]:8443", 8443},
		{"纯端口串", "18080", 18080},
		{"非法值", "127.0.0.1:abc", DefaultPanelPort},
		{"越界端口", "127.0.0.1:70000", DefaultPanelPort},
	}
	for _, c := range cases {
		t.Setenv("LISTEN_ADDR", c.listenAddr)
		if got := PanelPort(); got != c.want {
			t.Errorf("%s: PanelPort() = %d, want %d", c.name, got, c.want)
		}
	}
}
