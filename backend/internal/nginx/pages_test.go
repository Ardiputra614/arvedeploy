package nginx

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// longestHostname is 253 characters, the most ValidateHostname accepts.
var longestHostname = strings.TrimPrefix(strings.Repeat("."+strings.Repeat("a", 61), 4)+".com", ".")

func TestPagesAreSafeForNginx(t *testing.T) {
	if err := ValidateHostname(longestHostname); err != nil || len(longestHostname) > 253 {
		t.Fatalf("test hostname is not the longest valid one (%d): %v", len(longestHostname), err)
	}
	pages := map[string]string{
		"down": downPage(longestHostname), "maintenance": maintenancePage(longestHostname),
		"down.json": downJSON, "maintenance.json": maintenanceJSON,
	}
	for name, page := range pages {
		// nginx reads its configuration in 4096-byte blocks: a longer string is
		// rejected as "too long parameter".
		if strings.ContainsAny(page, "'$\\\n\r") || len(page) > 4000 {
			t.Errorf("%s page breaks the nginx parameter (len %d)", name, len(page))
		}
	}
	for _, page := range []string{downPage("app.example.com"), maintenancePage("app.example.com")} {
		for _, want := range []string{"<svg", "app.example.com", `http-equiv="refresh"`, "prefers-color-scheme:dark", "noindex"} {
			if !strings.Contains(page, want) {
				t.Errorf("page lacks %q", want)
			}
		}
		if strings.Contains(page, "http://") || strings.Contains(page, "https://") || strings.Contains(page, "src=") {
			t.Errorf("page must not load anything from elsewhere")
		}
	}
}

func TestNativeSiteShowsDownPage(t *testing.T) {
	out, err := RenderSiteConfig(SiteConfig{Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30001"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"error_page 502 503 504 =503 /__arvedeploy/down;",
		"location = /__arvedeploy/down {", "location = /__arvedeploy/down.json {",
		"internal;", "Retry-After 30 always", `Cache-Control "no-store" always`,
		`rewrite ^ /__arvedeploy/down.json last;`, "default_type application/json;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// Errors the app sends itself must reach the visitor unchanged.
	if strings.Contains(out, "proxy_intercept_errors") || strings.Contains(out, "/__arvedeploy/maintenance") {
		t.Errorf("unexpected directives:\n%s", out)
	}
}

func TestStaticSiteHasNoDownPage(t *testing.T) {
	out, err := RenderSiteConfig(SiteConfig{Hostname: "app.example.com", IsStatic: true, StaticRoot: "/srv/current"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "/__arvedeploy/") {
		t.Errorf("a static site has no upstream to watch:\n%s", out)
	}
}

// ArveGuard's include belongs in the app's own location only: never where
// payment callbacks pass during maintenance, on the redirect to HTTPS, or in
// static sites.
func TestArveGuardIncludeOnlyInTheAppLocation(t *testing.T) {
	const line = "include /etc/nginx/arveguard.d/app.example.com/*.conf;"
	app := SiteConfig{Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30123"}
	withTLS := app
	withTLS.EnableTLS, withTLS.SSLCertPath, withTLS.SSLKeyPath = true, "/c/fullchain.pem", "/c/privkey.pem"
	for name, cfg := range map[string]SiteConfig{"http": app, "https": withTLS} {
		out, err := RenderSiteConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(out, line) != 1 {
			t.Errorf("%s: want the include exactly once:\n%s", name, out)
		}
		before, after, _ := strings.Cut(out, line)
		open := before[strings.LastIndex(before, "location "):]
		if !strings.HasPrefix(open, "location / {") || !strings.HasPrefix(strings.TrimSpace(after), "proxy_pass http://127.0.0.1:30123;") {
			t.Errorf("%s: the include is not in the app's location:\n%s", name, out)
		}
	}
	maintenance := app
	maintenance.Maintenance = true
	for name, cfg := range map[string]SiteConfig{
		"maintenance": maintenance,
		"static":      {Hostname: "app.example.com", IsStatic: true, StaticRoot: "/srv/x"},
	} {
		if out, err := RenderSiteConfig(cfg); err != nil || strings.Contains(out, "arveguard") {
			t.Errorf("%s: must not hold the include (%v)", name, err)
		}
	}
	for _, bad := range []string{"../x.com", "a.com/..", "*.com", "a b.com", "a.com;", ""} {
		if ValidateHostname(bad) == nil {
			t.Errorf("hostname %q must be refused", bad)
		}
	}
}

// TestRenderedConfigPassesNginx runs the real "nginx -t" on every kind of
// site when nginx is installed (the E2E test and the server always have it).
func TestRenderedConfigPassesNginx(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx is not installed")
	}
	dir := t.TempDir()
	cert, key := writeTestCertificate(t, dir)
	base := SiteConfig{Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30001"}
	static := SiteConfig{Hostname: "app.example.com", IsStatic: true, StaticRoot: dir}
	cases := map[string]SiteConfig{"native": base, "static": static}
	for name, cfg := range map[string]SiteConfig{"native": base, "static": static} {
		cfg.Maintenance = true
		cases[name+"-maintenance"] = cfg
		cfg.EnableTLS, cfg.SSLCertPath, cfg.SSLKeyPath = true, cert, key
		cases[name+"-maintenance-tls"] = cfg
		cfg.Maintenance = false
		cases[name+"-tls"] = cfg
	}
	long := base
	long.Hostname = longestHostname
	cases["native-longest-hostname"] = long
	for name, cfg := range cases {
		site, err := RenderSiteConfig(cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sitePath := filepath.Join(dir, name+".conf")
		confPath := filepath.Join(dir, name+"-nginx.conf")
		conf := "pid " + filepath.Join(dir, "nginx.pid") + ";\nerror_log stderr;\nevents {}\nhttp {\n" +
			"server_names_hash_bucket_size 512;\naccess_log off;\ninclude " + sitePath + ";\n}\n"
		if err := os.WriteFile(sitePath, []byte(site), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bin, "-t", "-q", "-p", dir, "-e", "stderr", "-c", confPath).CombinedOutput(); err != nil {
			t.Errorf("%s: nginx -t failed: %v\n%s\n%s", name, err, out, site)
		}
	}
}

func writeTestCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "app.example.com"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"app.example.com"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, key
}
