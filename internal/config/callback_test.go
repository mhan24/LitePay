package config

import "testing"

func TestProductionCallbackTransportAndExactHost(t *testing.T) {
	c := Default()
	c.Server.BaseURL = "https://pay.example"
	c.Server.NotifyHosts = []string{"shop.example"}
	for _, raw := range []string{"http://shop.example/notify", "https://shop.example.evil/notify", "https://evil.shop.example/notify", "https://shop.example@evil.example/notify", "https://shop.example:444/notify", "https://shop.example./notify", "https://shop.example/notify#fragment"} {
		if err := c.ValidateNotifyURL(raw); err == nil {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{"https://shop.example/notify", "https://SHOP.example:443/notify", "https://shop.example:0443/notify"} {
		if err := c.ValidateNotifyURL(raw); err != nil {
			t.Fatal(raw, err)
		}
	}
	c.Server.NotifyHosts = nil
	if c.ValidateNotifyURL("https://shop.example/notify") == nil {
		t.Fatal("empty allowlist failed open")
	}
	c.Server.Production = false
	c.Server.BaseURL = "http://127.0.0.1:3000"
	if c.ValidateNotifyURL("http://127.0.0.1:65536/notify") == nil {
		t.Fatal("callback with an out-of-range port was accepted")
	}
	if err := c.ValidateNotifyURL("http://127.0.0.1:65535/notify"); err != nil {
		t.Fatal(err)
	}
}

func TestInternationalMerchantHostIdentity(t *testing.T) {
	c := Default()
	c.Server.BaseURL = "https://σ.example"
	c.Server.NotifyHosts = []string{"σ.example"}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateNotifyURL("https://ς.example/notify"); err == nil {
		t.Error("different internationalized callback host accepted")
	}
	if err := c.ValidateNotifyURL("https://xn--4xa.example/notify"); err != nil {
		t.Error("ASCII form of merchant host rejected", err)
	}
	c.Server.StoreURL = "https://xn--4xa.example/"
	if err := c.ValidateWebRoutes(); err == nil {
		t.Error("redirect to the gateway's own ASCII host accepted")
	}
}

func TestExplicitProductionModeCannotBeDisabledByHTTPBaseURL(t *testing.T) {
	c := Default()
	c.Server.BaseURL = "http://pay.example"
	c.Server.NotifyHosts = []string{"shop.example"}
	if err := c.normalize(); err == nil {
		t.Fatal("production HTTP base_url accepted")
	}
	if c.ValidateNotifyURL("http://shop.example/notify") == nil {
		t.Fatal("HTTP base_url weakened callback policy")
	}
	c = Default()
	c.Server.BaseURL = "https://pay.example"
	if err := c.normalize(); err == nil {
		t.Fatal("production missing allowlist accepted")
	}
	c.Server.NotifyHosts = []string{"shop.example"}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	c = Default()
	c.Server.Production = false
	if err := c.normalize(); err != nil {
		t.Fatal("explicit local development failed", err)
	}

	// Uppercase HTTPS scheme is normalized to lowercase so prefix checks for HSTS/Secure/callbacks cannot be bypassed.
	c = Default()
	c.Server.Production = true
	c.Server.BaseURL = "HTTPS://pay.example/"
	c.Server.NotifyHosts = []string{"shop.example"}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.Server.BaseURL != "https://pay.example" {
		t.Fatalf("expected normalized lowercase scheme, got %q", c.Server.BaseURL)
	}
	c.Server.Production = false
	c.Server.BaseURL = "HTTPS://pay.example"
	c.Server.NotifyHosts = nil
	if err := c.ValidateNotifyURL("http://shop.example/notify"); err == nil {
		t.Fatal("uppercase HTTPS base_url bypassed HTTPS callback requirement")
	}
	c.Server.BaseURL = "  https://pay.example  "
	if err := c.ValidateNotifyURL("http://shop.example/notify"); err == nil {
		t.Fatal("padded HTTPS base_url bypassed HTTPS callback requirement")
	}
	c.Server.NotifyHosts = []string{"shop.example"}
	if err := c.ValidateNotifyURL("https://shop.example/notify "); err == nil {
		t.Fatal("trailing whitespace notify_url accepted")
	}
	for _, badHost := range []string{".shop.example", "shop .example", "[::1]"} {
		c = Default()
		c.Server.Production = true
		c.Server.BaseURL = "https://pay.example"
		c.Server.NotifyHosts = []string{badHost}
		if err := c.normalize(); err == nil {
			t.Fatalf("invalid notify_host %q accepted", badHost)
		}
	}
}
