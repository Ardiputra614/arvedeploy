package nginx

import (
	"regexp"
	"strings"
	"testing"
)

func TestMaintenanceNativeKeepsCallbacksOpen(t *testing.T) {
	out, err := RenderSiteConfig(SiteConfig{
		Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:3000",
		EnableTLS: true, SSLCertPath: "/c.pem", SSLKeyPath: "/k.pem", Maintenance: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"return 503 '<!doctype html>", "Retry-After 3600", callbackPathPattern, "proxy_pass http://127.0.0.1:3000;", "Strict-Transport-Security"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "proxy_pass") != 1 {
		t.Errorf("only callbacks may be proxied:\n%s", out)
	}
}

func TestMaintenanceStaticServesNoFiles(t *testing.T) {
	out, err := RenderSiteConfig(SiteConfig{Hostname: "app.example.com", IsStatic: true, StaticRoot: "/srv/current", Maintenance: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "return 503") || strings.Contains(out, "/srv/current") || strings.Contains(out, "proxy_pass") {
		t.Errorf("unexpected static maintenance config:\n%s", out)
	}
}

func TestCallbackPathPattern(t *testing.T) {
	re := regexp.MustCompile("(?i)" + callbackPathPattern)
	for _, path := range []string{"/api/tripay/notify", "/api/v1/webhooks/midtrans", "/api/webhook/ipaymu", "/payment/callback", "/webhooks"} {
		if !re.MatchString(path) {
			t.Errorf("%s must stay open", path)
		}
	}
	for _, path := range []string{"/", "/api/notifications", "/checkout", "/webhook-guide", "/notifyme"} {
		if re.MatchString(path) {
			t.Errorf("%s must show the maintenance page", path)
		}
	}
}

func TestMaintenancePageIsSafeForNginx(t *testing.T) {
	if strings.ContainsAny(maintenancePage, "'$\\\n") || len(maintenancePage) > 4000 {
		t.Fatalf("page breaks the nginx parameter (len %d)", len(maintenancePage))
	}
}
