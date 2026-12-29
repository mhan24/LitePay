package config

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigParseErrorKeepsValuesOutOfStartupLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const value = "K9d3R"
	if err := os.WriteFile(path, []byte("admin:\n  session_hours: "+value+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "第 2 行") {
		t.Fatal("expected a configuration error identifying the file without its contents")
	}
}

func TestStartupConfigRequiresOneYAMLDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const first = "server:\n  production: false\nadmin:\n  path: /admin\n"
	for _, tail := range []string{"...\n# end\n", "---\nserver:\n  cancel_sync_required: true\n", "---\nadmin: [private-value\n", "---\n"} {
		if err := os.WriteFile(path, []byte(first+tail), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err != nil) != strings.HasPrefix(tail, "---") || (err != nil && strings.Contains(err.Error(), "private-value")) {
			t.Errorf("unexpected configuration result for %q: %v", tail, err)
		}
	}
}

func TestAdminPasswordPolicyAndSessionHours(t *testing.T) {
	// 1. Production rejects plaintext password when password is set.
	c := Default()
	c.Server.Production = true
	c.Server.BaseURL = "https://pay.example.com"
	c.Server.NotifyHosts = []string{"shop.example.com"}
	c.Server.TrustedProxies = []string{"127.0.0.1"}
	c.Admin.Password = "plaintext-long-password-123"
	if err := c.normalize(); err == nil || !strings.Contains(err.Error(), "bcrypt") {
		t.Fatalf("expected production plaintext password rejection, got: %v", err)
	}

	// 2. Production accepts valid $2a$, $2b$, and $2y$ bcrypt hashes and rejects malformed $2 hashes.
	for _, prefix := range []string{"$2a$", "$2b$", "$2y$"} {
		c = Default()
		c.Server.Production = true
		c.Server.BaseURL = "https://pay.example.com"
		c.Server.NotifyHosts = []string{"shop.example.com"}
		c.Server.TrustedProxies = []string{"127.0.0.1"}
		c.Admin.Password = prefix + "10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
		if !IsBcryptHash(c.Admin.Password) {
			t.Fatalf("expected %s to be recognized as bcrypt hash", prefix)
		}
		if err := c.normalize(); err != nil {
			t.Fatalf("expected %s hash accepted in production, got: %v", prefix, err)
		}
	}
	for _, badHash := range []string{"$2a$short", "$2y$not-valid-bcrypt-hash", "$2x$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"} {
		c = Default()
		c.Server.Production = true
		c.Server.BaseURL = "https://pay.example.com"
		c.Server.NotifyHosts = []string{"shop.example.com"}
		c.Server.TrustedProxies = []string{"127.0.0.1"}
		c.Admin.Password = badHash
		if IsBcryptHash(c.Admin.Password) {
			t.Fatalf("expected malformed hash %q to be rejected", badHash)
		}
		if err := c.normalize(); err == nil {
			t.Fatalf("expected malformed hash %q to fail normalize", badHash)
		}
	}

	// 3. Development mode requires at least 12 characters for plaintext password.
	c = Default()
	c.Server.Production = false
	c.Admin.Password = "short-pass1" // 11 chars
	if err := c.normalize(); err == nil || !strings.Contains(err.Error(), "12") {
		t.Fatalf("expected <12 char plaintext password rejection, got: %v", err)
	}
	c.Admin.Password = "twelve-chars" // 12 chars
	if err := c.normalize(); err != nil {
		t.Fatalf("expected 12 char plaintext password accepted in dev, got: %v", err)
	}

	// 4. Production caps session_hours at 72; dev caps at 720.
	c = Default()
	c.Server.Production = true
	c.Server.BaseURL = "https://pay.example.com"
	c.Server.NotifyHosts = []string{"shop.example.com"}
	c.Server.TrustedProxies = []string{"127.0.0.1"}
	c.Admin.SessionHours = 73
	if err := c.normalize(); err == nil || !strings.Contains(err.Error(), "72") {
		t.Fatalf("expected production session_hours > 72 rejection, got: %v", err)
	}
	c.Admin.SessionHours = 72
	if err := c.normalize(); err != nil {
		t.Fatalf("expected production session_hours = 72 accepted, got: %v", err)
	}
	c.Server.Production = false
	c.Admin.SessionHours = 120
	if err := c.normalize(); err != nil {
		t.Fatalf("expected dev session_hours = 120 accepted, got: %v", err)
	}
}

func TestProductionEmptyTrustedProxiesWarnsOnStartup(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	c := Default()
	c.Server.Production = true
	c.Server.BaseURL = "https://pay.example.com"
	c.Server.NotifyHosts = []string{"shop.example.com"}
	c.Server.TrustedProxies = nil
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var buf bytes.Buffer
	io.Copy(&buf, r)
	if !strings.Contains(buf.String(), "trusted_proxies") {
		t.Fatalf("expected trusted_proxies startup warning on stderr, got: %q", buf.String())
	}
}

func TestReadinessTokenMinimumLengthAtStartup(t *testing.T) {
	for _, token := range []string{"", "1234567890123456", "short", "123456789012345"} {
		for _, alias := range []bool{false, true} {
			c := Default()
			c.Server.Production = false
			if alias {
				c.Server.ProbeToken = token
			} else {
				c.Server.ReadinessToken = token
			}
			err := c.normalize()
			if (err != nil) != (token != "" && len(token) < 16) {
				t.Fatalf("token=%q alias=%v err=%v", token, alias, err)
			}
		}
	}
}

func TestGatewayAndStoreURLPortRange(t *testing.T) {
	for _, port := range []string{"0", "000", "1", "65535", "65536"} {
		wantValid := port == "1" || port == "65535"
		cfg := Default()
		cfg.Server.Production = false
		cfg.Server.BaseURL = "https://pay.example.com:" + port
		if err := cfg.normalize(); (err == nil) != wantValid {
			t.Errorf("base_url port %s: %v", port, err)
		}
		cfg.Server.BaseURL = "https://pay.example.com"
		cfg.Server.StoreURL = "https://shop.example.com:" + port + "/shop"
		if err := cfg.ValidateWebRoutes(); (err == nil) != wantValid {
			t.Errorf("store_url port %s: %v", port, err)
		}
	}
}

func TestNormalizeWebRoutesOrderAndPortChecks(t *testing.T) {
	c := Default()
	c.Server.Production = false
	c.Server.Addr = "[::]:9090"
	c.Server.StoreURL = "http://127.0.0.1:9090/shop"
	if err := c.normalize(); err == nil {
		t.Fatal("expected StoreURL pointing to inferred IPv6 gateway port to be rejected")
	}

	c = Default()
	c.Server.Production = false
	c.Server.BaseURL = "https://pay.example.com"
	c.Server.StoreURL = "https://pay.example.com:8443/shop"
	if err := c.normalize(); err != nil {
		t.Fatalf("expected different port on same host to be allowed as separate store site, got: %v", err)
	}

	c = Default()
	c.Server.Production = false
	c.Server.BaseURL = "https://pay.example.com"
	for _, port := range []string{"443", "00443"} {
		c.Server.StoreURL = "https://pay.example.com:" + port + "/shop"
		if err := c.normalize(); err == nil {
			t.Errorf("accepted gateway as store on default HTTPS port %s", port)
		}
	}

	// Trailing dot on StoreURL host must not bypass same-site redirect loop check.
	c = Default()
	c.Server.Production = false
	c.Server.BaseURL = "https://pay.example.com"
	c.Server.StoreURL = "https://pay.example.com./shop"
	if err := c.normalize(); err == nil {
		t.Fatal("expected trailing-dot same-site StoreURL to be rejected")
	}

	// Case-variant system route prefixes must also be rejected for admin.path.
	for _, badPath := range []string{"/API", "/Pay", "/Assets", "/Healthz", "/Readyz"} {
		c = Default()
		c.Server.Production = false
		c.Admin.Path = badPath
		if err := c.normalize(); err == nil {
			t.Fatalf("expected case-variant system admin.path %q to be rejected", badPath)
		}
	}

	// Empty or whitespace server.addr must default to 127.0.0.1:8080 instead of binding :80.
	c = Default()
	c.Server.Production = false
	c.Server.Addr = "   "
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.Server.Addr != "127.0.0.1:8080" {
		t.Fatalf("expected default server.addr 127.0.0.1:8080, got %q", c.Server.Addr)
	}
}
