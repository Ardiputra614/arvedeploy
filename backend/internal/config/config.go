package config

import (
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/access"
)

type Config struct {
	ListenAddr    string
	DatabaseDSN   string
	DataDir       string
	ReleasesDir   string
	ProjectsDir   string
	NginxSitesDir string
	NginxUseSudo  bool
	MasterKeyHex  string
	WebhookSecret string
	// GitHubAppWebhookSecret is the secret GitHub generated for an app created
	// from the dashboard (manifest flow). Webhooks may be signed with either.
	GitHubAppWebhookSecret string
	AccessMode             string // both | domain | ip
	SSLMode                string // auto | manual | off
	CanonicalDomain        string
	BuildConcurrency       int
	ApplyConcurrency       int
	MaxArtifactBytes       int64
	MinFreeDiskBytes       uint64
	MinFreeMemBytes        uint64
	RequestTimeout         time.Duration
	SessionTTL             time.Duration
	WorkerPollInterval     time.Duration
	Env                    string   // development | production
	TrustedProxies         []string // CIDRs or IPs trusted for X-Forwarded-For
	BootstrapAdminEmail    string
	BootstrapAdminPassword string
	ACMEEmail              string // contact email for Let's Encrypt (certbot)
	CertRoot               string // directory holding <hostname>/fullchain.pem
	CertbotBin             string
	CertbotWebroot         string
	RuntimeMode            string // process | systemd
	RuntimeBin             string
	RuntimeUseSudo         bool
	// AllowProcessRuntime permits the process runtime in production. It is off
	// by default because process mode executes tenant code as the control-plane
	// user, which can read control-plane secrets. Native hosts must use systemd;
	// container deployments that intentionally run processes must opt in.
	AllowProcessRuntime  bool
	BuildsDir            string
	BuildEnabled         bool
	BuildHelperBin       string
	BuildUseSudo         bool
	BuildTimeout         time.Duration
	BuildMaxArchiveBytes int64
	GitHubAPIURL         string
	GitHubAppID          int64
	GitHubAppSlug        string
	GitHubAppKeyPath     string
	GitHubClientID       string
	GitHubClientSecret   string
	// GitHubAllowedLogins are GitHub accounts (username or username:ID)
	// allowed to sign in with GitHub.
	// A new account is created for them on first sign-in with the owner role.
	GitHubAllowedLogins []string
	// PublicURL is the dashboard origin used for OAuth redirects, e.g.
	// https://panel.example.com. Defaults to https://<canonical domain>.
	PublicURL string
	// AccessTeam and AccessAUD name the Cloudflare Access application in
	// front of the panel, set by "arvedeploy panel tunnel".
	AccessTeam string
	AccessAUD  string
	// AppsDomain, when set, gives every project <slug>.<AppsDomain>
	// automatically (requires a wildcard DNS record).
	AppsDomain string
	// DrainTimeout is how long the previous native release keeps running
	// after traffic moved, so in-flight requests finish.
	DrainTimeout time.Duration
	// MaxQueuedJobs bounds pending build jobs across all projects and
	// MaxQueuedPerProject bounds them per project, so a burst of triggers
	// cannot grow the queue without limit on a small server.
	MaxQueuedJobs       int
	MaxQueuedPerProject int
}

func LoadFromEnv() (*Config, error) {
	cfg := &Config{
		ListenAddr:             getEnv("ARVEDEPLOY_LISTEN_ADDR", "127.0.0.1:8080"),
		DatabaseDSN:            getEnv("ARVEDEPLOY_DB_DSN", ""),
		DataDir:                getEnv("ARVEDEPLOY_DATA_DIR", "/var/lib/arvedeploy"),
		ReleasesDir:            getEnv("ARVEDEPLOY_RELEASES_DIR", "/var/lib/arvedeploy/releases"),
		ProjectsDir:            getEnv("ARVEDEPLOY_PROJECTS_DIR", "/var/lib/arvedeploy/projects"),
		NginxSitesDir:          getEnv("ARVEDEPLOY_NGINX_SITES_DIR", "/etc/nginx/arvedeploy.d"),
		NginxUseSudo:           getEnvBool("ARVEDEPLOY_NGINX_USE_SUDO", false),
		MasterKeyHex:           strings.TrimSpace(os.Getenv("ARVEDEPLOY_MASTER_KEY")),
		WebhookSecret:          os.Getenv("ARVEDEPLOY_WEBHOOK_SECRET"),
		GitHubAppWebhookSecret: os.Getenv("ARVEDEPLOY_GITHUB_APP_WEBHOOK_SECRET"),
		AccessMode:             getEnv("ARVEDEPLOY_ACCESS_MODE", "both"),
		SSLMode:                getEnv("ARVEDEPLOY_SSL_MODE", "auto"),
		CanonicalDomain:        os.Getenv("ARVEDEPLOY_CANONICAL_DOMAIN"),
		BuildConcurrency:       getEnvInt("ARVEDEPLOY_BUILD_CONCURRENCY", 0),
		ApplyConcurrency:       getEnvInt("ARVEDEPLOY_APPLY_CONCURRENCY", 1),
		MaxArtifactBytes:       getEnvInt64("ARVEDEPLOY_MAX_ARTIFACT_BYTES", 256*1024*1024),
		MinFreeDiskBytes:       uint64(getEnvInt64("ARVEDEPLOY_MIN_FREE_DISK_BYTES", 2*1024*1024*1024)),
		MinFreeMemBytes:        uint64(getEnvInt64("ARVEDEPLOY_MIN_FREE_MEM_BYTES", 256*1024*1024)),
		RequestTimeout:         30 * time.Second,
		SessionTTL:             12 * time.Hour,
		WorkerPollInterval:     2 * time.Second,
		Env:                    strings.ToLower(getEnv("ARVEDEPLOY_ENV", "production")),
		TrustedProxies:         splitCSV(os.Getenv("ARVEDEPLOY_TRUSTED_PROXIES")),
		BootstrapAdminEmail:    strings.TrimSpace(os.Getenv("ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL")),
		BootstrapAdminPassword: os.Getenv("ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD"),
		ACMEEmail:              strings.TrimSpace(os.Getenv("ARVEDEPLOY_ACME_EMAIL")),
		CertRoot:               getEnv("ARVEDEPLOY_CERT_ROOT", "/etc/letsencrypt/live"),
		CertbotBin:             getEnv("ARVEDEPLOY_CERTBOT_BIN", "certbot"),
		CertbotWebroot:         getEnv("ARVEDEPLOY_CERTBOT_WEBROOT", "/var/www/certbot"),
		RuntimeMode:            strings.ToLower(getEnv("ARVEDEPLOY_RUNTIME_MODE", "process")),
		RuntimeBin:             getEnv("ARVEDEPLOY_RUNTIME_BIN", "/usr/local/sbin/arvedeploy-runtime"),
		RuntimeUseSudo:         getEnvBool("ARVEDEPLOY_RUNTIME_USE_SUDO", false),
		AllowProcessRuntime:    getEnvBool("ARVEDEPLOY_ALLOW_PROCESS_RUNTIME", false),
		BuildsDir:              getEnv("ARVEDEPLOY_BUILDS_DIR", "/var/lib/arvedeploy/builds"),
		BuildEnabled:           getEnvBool("ARVEDEPLOY_BUILD_ENABLED", true),
		BuildHelperBin:         getEnv("ARVEDEPLOY_BUILD_HELPER_BIN", "/usr/local/sbin/arvedeploy-build"),
		BuildUseSudo:           getEnvBool("ARVEDEPLOY_BUILD_USE_SUDO", false),
		BuildTimeout:           getEnvDuration("ARVEDEPLOY_BUILD_TIMEOUT", 20*time.Minute),
		BuildMaxArchiveBytes:   getEnvInt64("ARVEDEPLOY_BUILD_MAX_ARCHIVE_BYTES", 256*1024*1024),
		GitHubAPIURL:           getEnv("ARVEDEPLOY_GITHUB_API_URL", "https://api.github.com"),
		GitHubAppID:            getEnvInt64("ARVEDEPLOY_GITHUB_APP_ID", 0),
		GitHubAppSlug:          strings.TrimSpace(os.Getenv("ARVEDEPLOY_GITHUB_APP_SLUG")),
		GitHubAppKeyPath:       strings.TrimSpace(os.Getenv("ARVEDEPLOY_GITHUB_APP_PRIVATE_KEY_FILE")),
		GitHubClientID:         strings.TrimSpace(os.Getenv("ARVEDEPLOY_GITHUB_CLIENT_ID")),
		GitHubClientSecret:     os.Getenv("ARVEDEPLOY_GITHUB_CLIENT_SECRET"),
		GitHubAllowedLogins:    splitCSV(os.Getenv("ARVEDEPLOY_GITHUB_ALLOWED_LOGINS")),
		PublicURL:              strings.TrimRight(strings.TrimSpace(os.Getenv("ARVEDEPLOY_PUBLIC_URL")), "/"),
		AccessTeam:             strings.TrimSpace(os.Getenv("ARVEDEPLOY_ACCESS_TEAM")),
		AccessAUD:              strings.TrimSpace(os.Getenv("ARVEDEPLOY_ACCESS_AUD")),
		AppsDomain:             strings.ToLower(strings.Trim(strings.TrimSpace(os.Getenv("ARVEDEPLOY_APPS_DOMAIN")), ".")),
		DrainTimeout:           getEnvDuration("ARVEDEPLOY_DRAIN_TIMEOUT", 10*time.Second),
		MaxQueuedJobs:          getEnvInt("ARVEDEPLOY_MAX_QUEUED_JOBS", 20),
		MaxQueuedPerProject:    getEnvInt("ARVEDEPLOY_MAX_QUEUED_PER_PROJECT", 3),
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// BaseURL returns the public dashboard origin used for OAuth redirects.
func (c *Config) BaseURL() string {
	if c.PublicURL != "" {
		return c.PublicURL
	}
	if c.CanonicalDomain != "" {
		return "https://" + c.CanonicalDomain
	}
	return ""
}

// GitHubLoginAllowed reports whether a GitHub account may create an ARVEDEPLOY
// account. An entry is "username:ID" (written by the arvedeploy command) or
// just "username". A username can be given up and taken by someone else, so an
// entry with an ID is matched by the ID alone.
func (c *Config) GitHubLoginAllowed(login string, id int64) bool {
	for _, allowed := range c.GitHubAllowedLogins {
		name, wantID, pinned := strings.Cut(strings.TrimPrefix(allowed, "@"), ":")
		if pinned {
			if n, err := strconv.ParseInt(wantID, 10, 64); err == nil && n > 0 && n == id {
				return true
			}
			continue
		}
		if name != "" && strings.EqualFold(name, login) {
			return true
		}
	}
	return false
}

func validHostname(h string) bool {
	if len(h) == 0 || len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// GitHubAppConfigured reports whether any GitHub App setting is present.
// Partial configuration is rejected by Validate so deployments never silently
// fall back to manual tokens.
func (c *Config) GitHubAppConfigured() bool {
	return c.GitHubAppID != 0 || c.GitHubAppSlug != "" || c.GitHubAppKeyPath != ""
}

func (c *Config) Validate() error {
	if err := access.Validate(c.AccessTeam, c.AccessAUD); err != nil {
		return err
	}
	if c.GitHubAppConfigured() && (c.GitHubAppID <= 0 || c.GitHubAppSlug == "" || c.GitHubAppKeyPath == "") {
		return errors.New("ARVEDEPLOY_GITHUB_APP_ID, ARVEDEPLOY_GITHUB_APP_SLUG and ARVEDEPLOY_GITHUB_APP_PRIVATE_KEY_FILE must be set together")
	}
	if c.GitHubClientSecret != "" && c.GitHubClientID == "" {
		return errors.New("ARVEDEPLOY_GITHUB_CLIENT_SECRET requires ARVEDEPLOY_GITHUB_CLIENT_ID")
	}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.Path != "" || u.RawQuery != "" {
			return errors.New("ARVEDEPLOY_PUBLIC_URL must be an origin like https://panel.example.com")
		}
		// http is allowed so a panel at http://IP:PORT can use the GitHub
		// redirect login. The password form travels over the same plain
		// connection, so https stays recommended but is not forced.
	}
	if c.AppsDomain != "" && !validHostname(c.AppsDomain) {
		return errors.New("ARVEDEPLOY_APPS_DOMAIN must be a hostname like apps.example.com")
	}
	if c.MaxQueuedJobs < 0 || c.MaxQueuedPerProject < 0 {
		return errors.New("ARVEDEPLOY_MAX_QUEUED_JOBS and ARVEDEPLOY_MAX_QUEUED_PER_PROJECT must be zero (unlimited) or positive")
	}
	if c.DrainTimeout < 0 || c.DrainTimeout > 10*time.Minute {
		return errors.New("ARVEDEPLOY_DRAIN_TIMEOUT must be between 0 and 10m")
	}
	switch c.AccessMode {
	case "both", "domain", "ip":
	default:
		return errors.New("invalid ARVEDEPLOY_ACCESS_MODE: must be both, domain, or ip")
	}
	switch c.SSLMode {
	case "auto", "manual", "off":
	default:
		return errors.New("invalid ARVEDEPLOY_SSL_MODE: must be auto, manual, or off")
	}
	switch c.Env {
	case "development", "production":
	default:
		return errors.New("invalid ARVEDEPLOY_ENV: must be development or production")
	}
	switch c.RuntimeMode {
	case "", "process", "systemd":
	default:
		return errors.New("invalid ARVEDEPLOY_RUNTIME_MODE: must be process or systemd")
	}
	if c.ApplyConcurrency < 1 {
		return errors.New("ARVEDEPLOY_APPLY_CONCURRENCY must be >= 1")
	}
	if c.BuildConcurrency < 0 {
		return errors.New("ARVEDEPLOY_BUILD_CONCURRENCY must be >= 0")
	}
	if c.BuildTimeout < 0 {
		return errors.New("ARVEDEPLOY_BUILD_TIMEOUT must not be negative")
	}
	if c.BuildMaxArchiveBytes < 0 {
		return errors.New("ARVEDEPLOY_BUILD_MAX_ARCHIVE_BYTES must not be negative")
	}
	if strings.TrimSpace(c.GitHubAPIURL) != "" {
		if u, err := url.Parse(c.GitHubAPIURL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("ARVEDEPLOY_GITHUB_API_URL must be an http(s) URL")
		} else if c.Env == "production" && u.Scheme != "https" {
			return errors.New("ARVEDEPLOY_GITHUB_API_URL must use https in production")
		}
	}
	if strings.TrimSpace(c.BuildHelperBin) != "" && !strings.HasPrefix(c.BuildHelperBin, "/") {
		return errors.New("ARVEDEPLOY_BUILD_HELPER_BIN must be an absolute path")
	}
	for _, p := range c.TrustedProxies {
		if ip := net.ParseIP(p); ip != nil {
			continue
		}
		if _, _, err := net.ParseCIDR(p); err != nil {
			return errors.New("invalid ARVEDEPLOY_TRUSTED_PROXIES entry: " + p)
		}
	}
	if c.Env == "production" {
		// Process mode runs tenant code as the control-plane user, which can
		// read the master key, database DSN, webhook secret, and GitHub token
		// files. Native production hosts must use the systemd sandbox. Container
		// deployments that deliberately run processes must opt in explicitly.
		if !strings.EqualFold(strings.TrimSpace(c.RuntimeMode), "systemd") && !c.AllowProcessRuntime {
			return errors.New("ARVEDEPLOY_RUNTIME_MODE must be systemd in production (set ARVEDEPLOY_ALLOW_PROCESS_RUNTIME=1 only for intentional container/process deployments)")
		}
		if strings.TrimSpace(c.DatabaseDSN) == "" {
			return errors.New("ARVEDEPLOY_DB_DSN is required in production (the in-memory store loses data on restart)")
		}
		if err := validateMasterKeyHex(c.MasterKeyHex); err != nil {
			return errors.New("ARVEDEPLOY_MASTER_KEY is required in production and must be 64 hex chars (32 bytes)")
		}
		if strings.TrimSpace(c.WebhookSecret) == "" {
			return errors.New("ARVEDEPLOY_WEBHOOK_SECRET is required in production")
		}
	} else if strings.TrimSpace(c.MasterKeyHex) != "" {
		if err := validateMasterKeyHex(c.MasterKeyHex); err != nil {
			return errors.New("ARVEDEPLOY_MASTER_KEY must be 64 hex chars (32 bytes) when set")
		}
	}
	if c.BootstrapAdminPassword != "" && len(c.BootstrapAdminPassword) < 12 {
		return errors.New("ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD must be at least 12 characters")
	}
	if c.BootstrapAdminEmail != "" && !strings.Contains(c.BootstrapAdminEmail, "@") {
		return errors.New("ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL must be a valid email address")
	}
	if c.ACMEEmail != "" && !strings.Contains(c.ACMEEmail, "@") {
		return errors.New("ARVEDEPLOY_ACME_EMAIL must be a valid email address")
	}
	return nil
}

func validateMasterKeyHex(v string) error {
	b, err := hex.DecodeString(strings.TrimSpace(v))
	if err != nil || len(b) != 32 {
		return errors.New("invalid master key")
	}
	return nil
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if parsed, err := time.ParseDuration(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func splitCSV(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
