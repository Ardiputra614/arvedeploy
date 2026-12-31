package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/admission"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/config"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/nginx"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/runtimever"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
	"github.com/arvedeploy/arvedeploy/internal/traffic"
	"github.com/arvedeploy/arvedeploy/internal/worker"
)

const (
	// About 30 seconds: a release may run its migrations before it listens
	// (ARVES GO DB_MIGRATE_ON_START), while the old release keeps serving.
	healthCheckAttempts = 30
	healthCheckInterval = time.Second
)

var version = "dev"

type httpHealthChecker struct {
	client   *http.Client
	Attempts int
	Interval time.Duration
}

func (h httpHealthChecker) Check(ctx context.Context, project *models.Project, release *models.Release) error {
	if project.Preset == models.PresetReactStatic {
		indexPath := filepath.Join(release.ArtifactPath, "index.html")
		info, err := os.Stat(indexPath)
		if err != nil {
			return fmt.Errorf("static release missing index.html: %w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("static release index.html is not a regular file")
		}
		return nil
	}
	if release.Port == 0 {
		return fmt.Errorf("non-static release %s has no allocated port", release.ID)
	}

	// Native processes need time to bind their port after start. Retry within a
	// bounded window instead of failing on the first connection error.
	attempts := h.Attempts
	if attempts <= 0 {
		attempts = 1
	}
	interval := h.Interval
	if interval <= 0 {
		interval = time.Second
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(interval):
			}
		}
		if err := h.checkOnce(ctx, project, release); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("health check failed after %d attempts: %w", attempts, lastErr)
}

func (h httpHealthChecker) checkOnce(ctx context.Context, project *models.Project, release *models.Release) error {
	targetURL := "http://127.0.0.1:" + strconv.Itoa(release.Port) + project.HealthCheckPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return healthStatusOK(project, resp.StatusCode)
}

// healthStatusOK: with the default path "/" the check only proves the app
// answers HTTP (any status below 500: many APIs return 404 for "/"). A
// specific path must answer the expected status, or any 2xx/3xx when the
// expected status is the default 200.
func healthStatusOK(project *models.Project, status int) error {
	want := project.HealthCheckStatus
	if want == 0 {
		want = http.StatusOK
	}
	if project.HealthCheckPath == "" || project.HealthCheckPath == "/" {
		if status < 500 {
			return nil
		}
		return fmt.Errorf("app answered %s with status %d", project.HealthCheckPath, status)
	}
	if status == want || (want == http.StatusOK && status >= 200 && status < 400) {
		return nil
	}
	return fmt.Errorf("unexpected health check status for %s: got %d, want %d", project.HealthCheckPath, status, want)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.LoadFromEnv()
	if err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	var st store.Store
	if cfg.DatabaseDSN != "" {
		ctx := context.Background()
		pgStore, err := store.NewPostgresStore(ctx, cfg.DatabaseDSN)
		if err != nil {
			logger.Error("failed to connect to postgres", "error", err)
			os.Exit(1)
		}
		defer pgStore.Close()
		st = pgStore
		logger.Info("using postgres store")
	} else {
		st = store.NewMemoryStore()
		logger.Info("using memory store (development mode)")
	}

	rt := &runtime.Manager{
		ReleasesDir: cfg.ReleasesDir,
		Mode:        cfg.RuntimeMode,
		RuntimeBin:  cfg.RuntimeBin,
		RunSudo:     cfg.RuntimeUseSudo,
	}
	sites := nginx.NewManager(cfg.NginxSitesDir, cfg.NginxUseSudo)

	// The worker needs the same master key as the API to decrypt runtime env vars
	// for native releases. Production config validation guarantees it is present.
	var masterKey []byte
	if strings.TrimSpace(cfg.MasterKeyHex) != "" {
		masterKey, err = hex.DecodeString(strings.TrimSpace(cfg.MasterKeyHex))
		if err != nil || len(masterKey) != 32 {
			logger.Error("ARVEDEPLOY_MASTER_KEY must be 64 hex chars (32 bytes)")
			os.Exit(1)
		}
	}

	githubApp, err := loadGitHubApp(cfg)
	if err != nil {
		logger.Error("GitHub App configuration is invalid", "error", err)
		os.Exit(1)
	}

	var builder worker.SourceBuilder
	if cfg.BuildEnabled {
		builder = &build.Engine{
			BuildsDir:       cfg.BuildsDir,
			ReleasesDir:     cfg.ReleasesDir,
			Timeout:         cfg.BuildTimeout,
			MaxArchiveBytes: cfg.BuildMaxArchiveBytes,
			Runner: &build.SystemRunner{
				HelperBin: cfg.BuildHelperBin,
				UseSudo:   cfg.BuildUseSudo,
			},
			TokenProvider: tokenProvider(st, githubApp, masterKey),
			Logger:        logger,
			Versions:      &runtimever.Resolver{},
		}
	}

	w := &worker.Worker{
		ID:    "worker-primary",
		Store: st,
		Admission: &admission.Controller{
			Provider:         admission.HostMetricsProvider{},
			MinFreeDiskBytes: cfg.MinFreeDiskBytes,
			MinFreeMemBytes:  cfg.MinFreeMemBytes,
		},
		Runtime:   rt,
		Health:    httpHealthChecker{client: &http.Client{Timeout: 5 * time.Second}, Attempts: healthCheckAttempts, Interval: healthCheckInterval},
		Switcher:  &traffic.Switcher{Runtime: rt, Nginx: sites, Store: st, SSLMode: cfg.SSLMode, CertRoot: cfg.CertRoot},
		Builder:   builder,
		DataDir:   cfg.DataDir,
		MasterKey: masterKey,
		Logger:    logger,

		EnsureToolchain: (&toolchain.Manager{Sudo: cfg.RuntimeUseSudo}).Ensure,

		DrainTimeout: cfg.DrainTimeout,
		AutoTLS:      cfg.SSLMode == "auto",
		CertRoot:     cfg.CertRoot,
	}
	// The Let's Encrypt email may be saved from the dashboard after the
	// worker started, so it is read again for every certificate request.
	w.Certs = &acme.Issuer{
		Email: cfg.ACMEEmail,
		EmailFunc: func(ctx context.Context) (string, error) {
			email, _, err := store.ACMEEmail(ctx, st, "")
			return email, err
		},
		CertRoot: cfg.CertRoot,
		Webroot:  cfg.CertbotWebroot,
		Bin:      cfg.CertbotBin,
		Runner:   acme.ExecRunner{Sudo: cfg.NginxUseSudo},
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger.Info("arvedeploy-worker starting", "version", version, "apply_concurrency", cfg.ApplyConcurrency)
	// A deployment this worker was running when it last stopped (for example
	// during an ARVEDEPLOY update) will never finish; end it now instead of
	// letting its 30-minute lease block the project's queue.
	if n, err := w.RecoverOrphanedJobs(ctx); err != nil {
		logger.Warn("recover interrupted deployments", "error", err)
	} else if n > 0 {
		logger.Info("ended deployments interrupted by the last worker stop", "count", n)
	}
	ticker := time.NewTicker(cfg.WorkerPollInterval)
	defer ticker.Stop()
	// Bring active releases back after a reboot or worker restart, then check
	// again periodically in case a unit was stopped outside ARVEDEPLOY.
	reconcile := func() {
		n, err := w.ReconcileActive(ctx)
		if err != nil {
			logger.Warn("reconcile active releases", "error", err)
		}
		if n > 0 {
			logger.Info("reconciled active releases", "restarted", n)
		}
		if _, err := w.ExpireGitHubBuilds(ctx); err != nil {
			logger.Warn("expire GitHub builds", "error", err)
		}
	}
	// Next to deployments, not between them: a long build must not keep a
	// stopped app down, and an app that hangs must not hold up a deploy.
	go func() {
		reconcileTicker := time.NewTicker(time.Minute)
		defer reconcileTicker.Stop()
		for {
			reconcile()
			select {
			case <-ctx.Done():
				return
			case <-reconcileTicker.C:
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			logger.Info("arvedeploy-worker stopped")
			return
		case <-ticker.C:
			if _, err := w.ProcessOnce(ctx); err != nil {
				logger.Warn("job finished with error", "error", err)
			}
		}
	}
}
