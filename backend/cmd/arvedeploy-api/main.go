package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/admission"
	"github.com/arvedeploy/arvedeploy/internal/api"
	"github.com/arvedeploy/arvedeploy/internal/config"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/nginx"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/traffic"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash-password" {
		if err := hashPasswordCommand(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "hash-password:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "files" {
		code, err := filesCommand(os.Args[2:], os.Stdin, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "files:", err)
		}
		os.Exit(code)
	}
	if len(os.Args) >= 2 && os.Args[1] == "backup" {
		if err := backupCommand(os.Args[2:], os.Stdout); err != nil {
			if err != errNotDue {
				fmt.Fprintln(os.Stderr, "backup:", err)
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "drive" {
		if err := driveCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "drive:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "nginx-guard" {
		if err := nginxGuardCommand(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "nginx-guard:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "nginx-site" {
		if err := nginxSiteCommand(os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "nginx-site:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "github-hook" {
		if err := githubHookCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "github-hook:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "cloudflare" {
		if err := cloudflareCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "cloudflare:", err)
			os.Exit(1)
		}
		return
	}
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

	if err := bootstrapAdmin(context.Background(), st, cfg, logger); err != nil {
		logger.Error("failed to bootstrap admin", "error", err)
		os.Exit(1)
	}

	srv, err := api.NewServer(cfg, st, admission.HostMetricsProvider{}, logger)
	if err != nil {
		logger.Error("failed to init server", "error", err)
		os.Exit(1)
	}
	srv.Switcher = &traffic.Switcher{
		Runtime:  srv.Runtime,
		Nginx:    nginx.NewManager(cfg.NginxSitesDir, cfg.NginxUseSudo),
		Store:    st,
		SSLMode:  cfg.SSLMode,
		CertRoot: cfg.CertRoot,
	}
	// TLS automation is always available. The Let's Encrypt contact email is
	// ARVEDEPLOY_ACME_EMAIL when set, otherwise the one saved in the
	// dashboard (Settings > HTTPS), read on every request.
	srv.CertIssuer = &acme.Issuer{
		Email:     cfg.ACMEEmail,
		EmailFunc: srv.ACMEEmail,
		CertRoot:  cfg.CertRoot,
		Webroot:   cfg.CertbotWebroot,
		Bin:       cfg.CertbotBin,
		Runner:    acme.ExecRunner{Sudo: cfg.NginxUseSudo},
	}

	srv.Toolchains = &toolchain.Manager{
		Sudo: cfg.RuntimeUseSudo,
		OnDone: func(name string, err error) {
			if err != nil {
				logger.Error("toolchain install failed", "toolchain", name, "error", err)
				return
			}
			logger.Info("toolchain installed", "toolchain", name)
		},
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.RequestTimeout,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("arvedeploy-api starting", "version", version, "addr", cfg.ListenAddr, "access_mode", cfg.AccessMode)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	logger.Info("arvedeploy-api stopped")
}

// bootstrapAdmin creates an initial owner account only when explicit env vars are provided.
// It never creates a default password and never logs secrets. In production it fails
// closed when the store has no users and no bootstrap credentials are supplied.
func bootstrapAdmin(ctx context.Context, st store.Store, cfg *config.Config, logger *slog.Logger) error {
	count, err := st.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	email := strings.TrimSpace(cfg.BootstrapAdminEmail)
	password := cfg.BootstrapAdminPassword
	if email == "" || password == "" {
		if cfg.Env == "production" {
			return errors.New("no users exist: set ARVEDEPLOY_BOOTSTRAP_ADMIN_EMAIL and ARVEDEPLOY_BOOTSTRAP_ADMIN_PASSWORD to create the first admin")
		}
		logger.Warn("no users exist; set bootstrap env vars to create the first admin")
		return nil
	}
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return err
	}
	userID := "usr_bootstrap_admin"
	user := &models.User{ID: userID, Email: email, PasswordHash: hash, Status: "active", CreatedAt: time.Now().UTC()}
	if err := st.CreateUser(ctx, user); err != nil {
		return err
	}
	if err := st.AddMembership(ctx, &models.Membership{ID: "mbr_bootstrap_owner", UserID: userID, Role: models.RoleOwner, ScopeType: "global", ScopeID: "", CreatedAt: time.Now().UTC()}); err != nil {
		// If membership already exists in a persistent store, ignore duplicate.
		if !errors.Is(err, store.ErrDuplicate) {
			return err
		}
	}
	logger.Info("bootstrap admin created", "email", email)
	return nil
}
