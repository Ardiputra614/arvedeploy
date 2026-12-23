package config

import (
	"strings"
	"testing"
	"time"
)

func validProductionConfig() *Config {
	return &Config{
		AccessMode:       "both",
		SSLMode:          "auto",
		Env:              "production",
		RuntimeMode:      "systemd",
		DatabaseDSN:      "postgres://arvedeploy:secret@127.0.0.1:5432/arvedeploy?sslmode=disable",
		ApplyConcurrency: 1,
		MasterKeyHex:     strings.Repeat("ab", 32),
		WebhookSecret:    "test-webhook-secret",
	}
}

func TestValidateProductionRequiresDatabaseDSN(t *testing.T) {
	cfg := validProductionConfig()
	cfg.DatabaseDSN = "  "
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected production without database DSN to fail")
	}
}

func TestValidateProductionRequiresMasterKeyAndWebhookSecret(t *testing.T) {
	cfg := validProductionConfig()
	cfg.MasterKeyHex = ""
	cfg.WebhookSecret = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected production config without secrets to fail")
	}

	cfg = validProductionConfig()
	cfg.MasterKeyHex = "11" // invalid length/hex
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid master key to fail")
	}

	cfg = validProductionConfig()
	cfg.WebhookSecret = "  "
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected missing webhook secret to fail")
	}

	if err := validProductionConfig().Validate(); err != nil {
		t.Fatalf("expected valid production config, got %v", err)
	}
}

func TestValidateProductionRequiresSystemdRuntime(t *testing.T) {
	cfg := validProductionConfig()
	cfg.RuntimeMode = "process"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected process runtime to be rejected in production by default")
	}

	cfg.AllowProcessRuntime = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected explicit process-runtime opt-in to be accepted: %v", err)
	}
}

func TestValidateRejectsInvalidEnums(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"access mode", func(c *Config) { c.AccessMode = "public" }},
		{"ssl mode", func(c *Config) { c.SSLMode = "maybe" }},
		{"env", func(c *Config) { c.Env = "staging" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validProductionConfig()
			tc.mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestValidateAllowsDevelopmentWithoutMasterKey(t *testing.T) {
	cfg := validProductionConfig()
	cfg.Env = "development"
	cfg.DatabaseDSN = ""
	cfg.MasterKeyHex = ""
	cfg.WebhookSecret = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("development config should be valid: %v", err)
	}

	cfg.MasterKeyHex = "not-a-key"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid master key to be rejected when set")
	}
}

func TestValidateConcurrency(t *testing.T) {
	cfg := validProductionConfig()
	cfg.ApplyConcurrency = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected zero apply concurrency to be rejected")
	}

	cfg = validProductionConfig()
	cfg.BuildConcurrency = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected negative build concurrency to be rejected")
	}
}

func TestValidateTrustedProxies(t *testing.T) {
	cfg := validProductionConfig()
	cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8", "::1"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid proxies: %v", err)
	}

	cfg.TrustedProxies = []string{"not-an-ip"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid proxy entry to be rejected")
	}
}

func TestValidateBootstrapAdmin(t *testing.T) {
	cfg := validProductionConfig()
	cfg.BootstrapAdminEmail = "owner@example.com"
	cfg.BootstrapAdminPassword = "short"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected short bootstrap password to be rejected")
	}

	cfg.BootstrapAdminPassword = "long-enough-password"
	cfg.BootstrapAdminEmail = "not-an-email"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid bootstrap email to be rejected")
	}

	cfg.BootstrapAdminEmail = "owner@example.com"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid bootstrap credentials: %v", err)
	}
}

func TestLoadFromEnvFailsClosedInProduction(t *testing.T) {
	t.Setenv("ARVEDEPLOY_ENV", "production")
	t.Setenv("ARVEDEPLOY_DB_DSN", "")
	t.Setenv("ARVEDEPLOY_MASTER_KEY", "")
	t.Setenv("ARVEDEPLOY_WEBHOOK_SECRET", "")
	t.Setenv("ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL", "")
	t.Setenv("ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD", "")

	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected production config without secrets to fail")
	}

	t.Setenv("ARVEDEPLOY_DB_DSN", "postgres://arvedeploy:secret@127.0.0.1:5432/arvedeploy?sslmode=disable")
	t.Setenv("ARVEDEPLOY_MASTER_KEY", strings.Repeat("ab", 32))
	t.Setenv("ARVEDEPLOY_WEBHOOK_SECRET", "test-webhook-secret")
	t.Setenv("ARVEDEPLOY_RUNTIME_MODE", "systemd")
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("expected valid production config: %v", err)
	}
	if cfg.Env != "production" {
		t.Fatalf("expected production env, got %q", cfg.Env)
	}
}

func TestLoadFromEnvParsesTrustedProxies(t *testing.T) {
	t.Setenv("ARVEDEPLOY_ENV", "development")
	t.Setenv("ARVEDEPLOY_MASTER_KEY", "")
	t.Setenv("ARVEDEPLOY_WEBHOOK_SECRET", "")
	t.Setenv("ARVEDEPLOY_TRUSTED_PROXIES", "127.0.0.1, 10.0.0.0/8 ,,::1")

	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	want := []string{"127.0.0.1", "10.0.0.0/8", "::1"}
	if len(cfg.TrustedProxies) != len(want) {
		t.Fatalf("expected %d proxies, got %v", len(want), cfg.TrustedProxies)
	}
	for i := range want {
		if cfg.TrustedProxies[i] != want[i] {
			t.Fatalf("proxy %d: expected %q, got %q", i, want[i], cfg.TrustedProxies[i])
		}
	}
}

func TestGitHubAppPartialConfigRejected(t *testing.T) {
	base := Config{AccessMode: "both", SSLMode: "off", Env: "development", RuntimeMode: "process", ApplyConcurrency: 1}
	partial := base
	partial.GitHubAppID = 123
	if err := partial.Validate(); err == nil || !strings.Contains(err.Error(), "GITHUB_APP") {
		t.Fatalf("expected partial GitHub App config to be rejected, got %v", err)
	}
	secretOnly := base
	secretOnly.GitHubClientSecret = "x"
	if err := secretOnly.Validate(); err == nil || !strings.Contains(err.Error(), "CLIENT_ID") {
		t.Fatalf("expected client secret without id to be rejected, got %v", err)
	}
}

func TestPublicURLAppsDomainAndAllowedLogins(t *testing.T) {
	base := Config{AccessMode: "both", SSLMode: "off", Env: "development", RuntimeMode: "process", ApplyConcurrency: 1, DrainTimeout: 10 * time.Second}
	bad := base
	bad.PublicURL = "https://panel.example.com/path"
	if err := bad.Validate(); err == nil {
		t.Fatal("public url with path must be rejected")
	}
	bad = base
	bad.AppsDomain = "-bad.example.com"
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid apps domain must be rejected")
	}
	good := base
	good.CanonicalDomain = "panel.example.com"
	good.AppsDomain = "apps.example.com"
	good.GitHubAllowedLogins = []string{"@Octo", "hubot"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	if good.BaseURL() != "https://panel.example.com" {
		t.Fatalf("BaseURL = %s", good.BaseURL())
	}
	if !good.GitHubLoginAllowed("octo", 1) || !good.GitHubLoginAllowed("HUBOT", 2) || good.GitHubLoginAllowed("mallory", 3) {
		t.Fatal("GitHubLoginAllowed mismatch")
	}
}

func TestValidatePublicURL(t *testing.T) {
	for _, ok := range []string{"https://panel.example.com", "http://203.0.113.7:24085"} {
		cfg := validProductionConfig()
		cfg.PublicURL = ok
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s: expected valid, got %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://x.example.com", "http://203.0.113.7:24085/y4ye6j1l", "panel.example.com"} {
		cfg := validProductionConfig()
		cfg.PublicURL = bad
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: expected error", bad)
		}
	}
}

func TestGitHubLoginAllowedByID(t *testing.T) {
	c := &Config{GitHubAllowedLogins: []string{"octo:583231", "bad:", "worse:x"}}
	if !c.GitHubLoginAllowed("octo", 583231) || !c.GitHubLoginAllowed("renamed", 583231) {
		t.Fatal("the pinned account must be allowed, also after a rename")
	}
	for _, login := range []string{"octo", "bad", "worse", ""} {
		if c.GitHubLoginAllowed(login, 99) || c.GitHubLoginAllowed(login, 0) {
			t.Fatalf("%q with another ID must be refused", login)
		}
	}
}
