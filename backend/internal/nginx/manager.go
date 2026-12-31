package nginx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

var (
	ErrInvalidHostname = errors.New("invalid hostname: rejected to prevent nginx config injection")
	hostnameRegex      = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$`)
	siteNameRegex      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	upstreamRegex      = regexp.MustCompile(`^http://(127\.0\.0\.1|\[::1\]):([0-9]{1,5})$`)
)

type SiteConfig struct {
	Hostname    string
	IsStatic    bool
	StaticRoot  string
	UpstreamURL string
	EnableTLS   bool
	SSLCertPath string
	SSLKeyPath  string
	// Maintenance answers every request with a 503 page, except payment and
	// webhook callbacks of native apps (see callbackPathPattern). Native apps
	// also get the "down" page (pages.go) whenever nginx cannot reach them.
	Maintenance bool
}

// callbackPathPattern matches URIs with a path segment webhook, webhooks,
// callback or notify (/api/tripay/notify, /api/v1/webhooks/midtrans). They
// still reach the app during maintenance so no payment result is lost.
const callbackPathPattern = `(?:/)(?:webhooks?|callback|notify)(?:/|$)`

const siteTemplateText = `{{define "proxy"}}
        proxy_pass {{.UpstreamURL}};
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        # WebSocket/SSE upgrades for native applications.
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        # App unreachable (stopped, restarting, crashed, still starting): show
        # the ARVEDEPLOY page. Only errors nginx makes itself; error pages the
        # app sends (a 500, a JSON 503) reach the visitor unchanged.
        error_page 502 503 504 =503 /__arvedeploy/down;{{end -}}
{{define "page"}}
        internal;
        types { }
        default_type {{.Type}};
        charset utf-8;
        add_header Retry-After {{.Retry}} always;
        add_header Cache-Control "no-store" always;
        add_header X-Content-Type-Options nosniff always;
        add_header X-Frame-Options SAMEORIGIN always;
{{- if .TLS}}
        add_header Strict-Transport-Security "max-age=31536000" always;
{{- end}}{{end -}}
{{define "pages"}}
    location = /__arvedeploy/{{.Name}} {
{{- template "page" (pageArgs "text/html" .Retry .TLS)}}
        if ($http_accept ~* "application/json") {
            rewrite ^ /__arvedeploy/{{.Name}}.json last;
        }
        return 503 '{{.HTML}}';
    }
    location = /__arvedeploy/{{.Name}}.json {
{{- template "page" (pageArgs "application/json" .Retry .TLS)}}
        return 503 '{{.JSON}}';
    }{{end -}}
# Managed by ARVEDEPLOY. Do not edit by hand.
server {
    listen 80;
    server_name {{.Hostname}};

    location /.well-known/acme-challenge/ {
        root /var/www/certbot;
    }
{{- if .EnableTLS}}
    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl http2;
    server_name {{.Hostname}};

    ssl_certificate {{.SSLCertPath}};
    ssl_certificate_key {{.SSLKeyPath}};
    ssl_protocols TLSv1.2 TLSv1.3;
    add_header Strict-Transport-Security "max-age=31536000" always;
{{- end}}

    add_header X-Content-Type-Options nosniff always;
    add_header X-Frame-Options SAMEORIGIN always;
{{- if not .IsStatic}}
{{- template "pages" (downPages .)}}
{{- end}}

{{- if .Maintenance}}
{{- template "pages" (maintenancePages .)}}
{{- if not .IsStatic}}
    client_max_body_size 64m;
    # Payment and webhook callbacks still reach the app.
    location ~* "{{callbackPattern}}" {
{{- template "proxy" .}}
    }
{{- end}}
    location / {
        error_page 503 /__arvedeploy/maintenance;
        return 503;
    }
{{- else if .IsStatic}}
    root {{.StaticRoot}};
    index index.html;
    location / {
        try_files $uri $uri/ /index.html;
    }
{{- else}}
    # Nginx defaults to 1 MB; uploads in Laravel/WordPress apps need more.
    client_max_body_size 64m;
    location / {
        # Login door set up by ArveGuard, if this server has one. Only root
        # can write this folder; without it the line does nothing.
        include /etc/nginx/arveguard.d/{{.Hostname}}/*.conf;
{{- template "proxy" .}}
    }
{{- end}}
}
`

// pageSet is one ARVEDEPLOY page (HTML and JSON) served from nginx itself.
type pageSet struct {
	Name, Retry, HTML, JSON string
	TLS                     bool
}

var siteTmpl = template.Must(template.New("nginx_site").Funcs(template.FuncMap{
	"callbackPattern": func() string { return callbackPathPattern },
	"downPages": func(c SiteConfig) pageSet {
		return pageSet{Name: "down", Retry: downRetrySeconds, HTML: downPage(c.Hostname), JSON: downJSON, TLS: c.EnableTLS}
	},
	"maintenancePages": func(c SiteConfig) pageSet {
		return pageSet{Name: "maintenance", Retry: maintenanceRetrySeconds, HTML: maintenancePage(c.Hostname), JSON: maintenanceJSON, TLS: c.EnableTLS}
	},
	"pageArgs": func(typ, retry string, tls bool) map[string]any {
		return map[string]any{"Type": typ, "Retry": retry, "TLS": tls}
	},
}).Parse(siteTemplateText))

func ValidateHostname(hostname string) error {
	if len(hostname) > 253 || strings.ContainsAny(hostname, " \t\r\n;{}#$\"'\\/") {
		return ErrInvalidHostname
	}
	if !hostnameRegex.MatchString(hostname) {
		return ErrInvalidHostname
	}
	return nil
}

func RenderSiteConfig(cfg SiteConfig) (string, error) {
	if err := ValidateHostname(cfg.Hostname); err != nil {
		return "", err
	}
	if cfg.IsStatic && (cfg.StaticRoot == "" || strings.ContainsAny(cfg.StaticRoot, ";{}\n\r")) {
		return "", errors.New("invalid static root path")
	}
	if !cfg.IsStatic {
		if cfg.UpstreamURL == "" || strings.ContainsAny(cfg.UpstreamURL, ";{}\n\r") {
			return "", errors.New("invalid upstream url")
		}
		if !upstreamRegex.MatchString(cfg.UpstreamURL) {
			return "", errors.New("upstream url must be http://127.0.0.1:<port> or http://[::1]:<port>")
		}
	}
	if cfg.EnableTLS && (cfg.SSLCertPath == "" || cfg.SSLKeyPath == "" || strings.ContainsAny(cfg.SSLCertPath+cfg.SSLKeyPath, ";{}\n\r")) {
		return "", errors.New("invalid TLS certificate paths")
	}
	var buf bytes.Buffer
	if err := siteTmpl.Execute(&buf, cfg); err != nil {
		return "", err
	}
	return buf.String(), nil
}

type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) error
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	return runCommand(ctx, strings.Join(append([]string{name}, args...), " "), name, args...)
}

// runCommand runs name and names it label in the error.
func runCommand(ctx context.Context, label, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %w: %s", label, err, strings.TrimSpace(string(out)))
	}
	return nil
}

type Manager struct {
	SitesDir string
	Runner   CommandRunner
	// Helper sends every change to the root helper (see helper.go) instead of
	// writing nginx configuration in this process. Production uses it: the
	// service account cannot write the sites directory or reload nginx.
	Helper HelperFunc
}

// NewManager returns the manager the API and worker use. With useSudo, site
// changes go through the root helper "arvedeploy-api nginx-site".
func NewManager(sitesDir string, useSudo bool) *Manager {
	m := &Manager{SitesDir: sitesDir, Runner: ExecRunner{}}
	if useSudo {
		m.Helper = sudoHelper
	}
	return m
}

// ApplySiteConfig writes config atomically, tests with nginx -t, reloads nginx, and rolls back on error.
func (m *Manager) ApplySiteConfig(ctx context.Context, siteName string, cfg SiteConfig) error {
	if !siteNameRegex.MatchString(siteName) {
		return errors.New("invalid site name")
	}
	if m.Helper != nil {
		return m.applyWithHelper(ctx, siteName, cfg)
	}
	if strings.TrimSpace(m.SitesDir) == "" {
		return errors.New("nginx sites directory is not configured")
	}
	if m.Runner == nil {
		return errors.New("nginx command runner is not configured")
	}
	rendered, err := RenderSiteConfig(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.SitesDir, 0o755); err != nil {
		return err
	}
	targetPath := filepath.Join(m.SitesDir, siteName+".conf")
	backupBytes, hadExisting := []byte(nil), false
	if existing, err := os.ReadFile(targetPath); err == nil {
		backupBytes = existing
		hadExisting = true
	}

	// Write to a unique temp file in the same directory, then rename, so a
	// concurrent site apply can never observe a partially written config.
	tmpFile, err := os.CreateTemp(m.SitesDir, siteName+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	if err := tmpFile.Chmod(0o644); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.WriteString(rendered); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}

	rollback := func() {
		if hadExisting {
			_ = os.WriteFile(targetPath, backupBytes, 0o644)
		} else {
			_ = os.Remove(targetPath)
		}
	}

	if err := m.Runner.Run(ctx, "nginx", "-t"); err != nil {
		rollback()
		return fmt.Errorf("nginx -t failed (rolled back): %w", err)
	}
	if err := m.Runner.Run(ctx, "systemctl", "reload", "nginx"); err != nil {
		rollback()
		return fmt.Errorf("nginx reload failed (rolled back): %w", err)
	}
	_ = os.Remove(targetPath + brokenSuffix)
	return nil
}

// RemoveSiteConfig removes a site file, validates nginx, and reloads it. The
// previous file is restored when nginx rejects the resulting configuration.
func (m *Manager) RemoveSiteConfig(ctx context.Context, siteName string) error {
	if !siteNameRegex.MatchString(siteName) {
		return errors.New("invalid site name")
	}
	if m.Helper != nil {
		return m.removeWithHelper(ctx, siteName)
	}
	if strings.TrimSpace(m.SitesDir) == "" {
		return errors.New("nginx sites directory is not configured")
	}
	if m.Runner == nil {
		return errors.New("nginx command runner is not configured")
	}
	targetPath := filepath.Join(m.SitesDir, siteName+".conf")
	_ = os.Remove(targetPath + brokenSuffix)
	backupBytes, err := os.ReadFile(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.Remove(targetPath); err != nil {
		return err
	}
	rollback := func() { _ = os.WriteFile(targetPath, backupBytes, 0o644) }
	if err := m.Runner.Run(ctx, "nginx", "-t"); err != nil {
		rollback()
		return fmt.Errorf("nginx -t failed after site removal (rolled back): %w", err)
	}
	if err := m.Runner.Run(ctx, "systemctl", "reload", "nginx"); err != nil {
		rollback()
		return fmt.Errorf("nginx reload failed after site removal (rolled back): %w", err)
	}
	return nil
}
