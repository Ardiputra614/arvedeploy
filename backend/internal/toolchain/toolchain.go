// Package toolchain reports and installs the language toolchains (Go,
// Node.js, PHP) used by source builds, through the root helper
// scripts/arvedeploy-toolchain.
package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Names lists the toolchains the helper manages, in display order.
var Names = []string{"go", "node", "php", "mariadb", "pgclient"}

// ErrUnknown is returned for a toolchain name the helper does not manage.
var ErrUnknown = errors.New("unknown toolchain")

// ErrBusy is returned when an install of the same toolchain is running.
var ErrBusy = errors.New("toolchain install already running")

// Toolchain is one entry of the helper's status output.
type Toolchain struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
	Path      string `json:"path"`
	// Source is "arvedeploy" (pinned download) or "system".
	Source string `json:"source"`
	// State is ready, missing, installing or failed.
	State string `json:"state"`
	Error string `json:"error"`
	// Versions lists other versions installed for projects that asked for
	// them (go.mod, .nvmrc or the project settings), next to the pinned one.
	Versions []string `json:"versions"`
}

// Runner executes the helper and returns its combined output.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Manager runs the helper. Installs run in the background because a PHP
// download is large; Status reports progress.
type Manager struct {
	Bin string
	// DBBin is the per-project database helper (scripts/arvedeploy-db).
	DBBin          string
	Sudo           bool
	Run            Runner
	InstallTimeout time.Duration
	// OnDone is called after a background install finishes (for audit/logs).
	OnDone func(name string, err error)

	mu         sync.Mutex
	installing map[string]bool
}

func (m *Manager) run(ctx context.Context, args ...string) ([]byte, error) {
	bin := m.Bin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-toolchain"
	}
	return m.exec(ctx, bin, args...)
}

func (m *Manager) exec(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if m.Run != nil {
		// Tests see only the arguments; "create" identifies the DB helper.
		return m.Run(ctx, args...)
	}
	var cmd *exec.Cmd
	if m.Sudo {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{"-n", bin}, args...)...) //nolint:gosec // fixed helper path
	} else {
		cmd = exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed helper path
	}
	return cmd.CombinedOutput()
}

// Valid reports whether name is a managed toolchain.
func Valid(name string) bool {
	for _, n := range Names {
		if n == name {
			return true
		}
	}
	return false
}

// Status returns every managed toolchain. An install started by this process
// is reported as installing even before the helper has written its state.
func (m *Manager) Status(ctx context.Context) ([]Toolchain, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := m.run(ctx, "status")
	if err != nil {
		return nil, fmt.Errorf("toolchain status: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var list []Toolchain
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse toolchain status: %w", err)
	}
	m.mu.Lock()
	for i := range list {
		if m.installing[list[i].Name] {
			list[i].State = "installing"
			list[i].Error = ""
		}
	}
	m.mu.Unlock()
	return list, nil
}

// Install starts a background (re)install of name.
func (m *Manager) Install(name string) error {
	if !Valid(name) {
		return ErrUnknown
	}
	m.mu.Lock()
	if m.installing == nil {
		m.installing = map[string]bool{}
	}
	if m.installing[name] {
		m.mu.Unlock()
		return ErrBusy
	}
	m.installing[name] = true
	m.mu.Unlock()

	timeout := m.InstallTimeout
	if timeout <= 0 {
		timeout = 20 * time.Minute
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		out, err := m.run(ctx, "install", name)
		if err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		m.mu.Lock()
		delete(m.installing, name)
		m.mu.Unlock()
		if m.OnDone != nil {
			m.OnDone(name, err)
		}
	}()
	return nil
}

// Ensure installs a toolchain if it is missing and waits for it. An empty
// version is the pinned one.
func (m *Manager) Ensure(ctx context.Context, name, version string) error {
	args := []string{"ensure", name}
	if version != "" {
		args = []string{"ensure-version", name, version}
	}
	if out, err := m.run(ctx, args...); err != nil {
		return fmt.Errorf("install %s %s: %w: %s", name, version, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ErrDatabaseServerMissing means MariaDB is not installed or not running.
var ErrDatabaseServerMissing = errors.New("MariaDB is not installed")

// DBCredentials are the connection details of a project database.
type DBCredentials struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// DatabaseServerReady reports whether MariaDB is installed and running.
func (m *Manager) DatabaseServerReady(ctx context.Context) (bool, error) {
	list, err := m.Status(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range list {
		if t.Name == "mariadb" {
			return t.Installed && t.State == "ready" && strings.Contains(t.Version, "(running)"), nil
		}
	}
	return false, nil
}

// CreateDatabase creates (or resets the password of) the MariaDB database
// and user for a project key.
func (m *Manager) CreateDatabase(ctx context.Context, appKey string) (*DBCredentials, error) {
	bin := m.DBBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-db"
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, err := m.exec(ctx, bin, "create", appKey)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "not installed") || strings.Contains(msg, "not running") {
			return nil, ErrDatabaseServerMissing
		}
		return nil, fmt.Errorf("create database: %w: %s", err, msg)
	}
	var c DBCredentials
	// systemd-run --pipe may add nothing else, but take the last JSON line.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &c); err != nil || c.Database == "" || c.Password == "" {
		return nil, errors.New("create database: unexpected helper output")
	}
	return &c, nil
}

// DropDatabase deletes the project's MariaDB database and user. Used only
// when a project is deleted together with its data.
func (m *Manager) DropDatabase(ctx context.Context, appKey string) error {
	bin := m.DBBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-db"
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, err := m.exec(ctx, bin, "drop", appKey)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "not installed") || strings.Contains(msg, "not running") {
			return ErrDatabaseServerMissing
		}
		return fmt.Errorf("drop database: %w: %s", err, msg)
	}
	return nil
}

// ErrPostgresMissing means PostgreSQL is not installed or not running.
var ErrPostgresMissing = errors.New("PostgreSQL is not running")

// CreatePostgresDatabase creates (or resets the password of) the project's
// PostgreSQL database and its own login role in the server's PostgreSQL.
func (m *Manager) CreatePostgresDatabase(ctx context.Context, appKey string) (*DBCredentials, error) {
	bin := m.DBBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-db"
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, err := m.exec(ctx, bin, "pg-create", appKey)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "not installed") || strings.Contains(msg, "not running") {
			return nil, ErrPostgresMissing
		}
		return nil, fmt.Errorf("create postgres database: %w: %s", err, msg)
	}
	var c DBCredentials
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &c); err != nil || c.Database == "" || c.Password == "" || c.Port <= 0 {
		return nil, errors.New("create postgres database: unexpected helper output")
	}
	return &c, nil
}

// DropPostgresDatabase deletes the project's PostgreSQL database and role.
// Used only when a project is deleted together with its data.
func (m *Manager) DropPostgresDatabase(ctx context.Context, appKey string) error {
	bin := m.DBBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-db"
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	out, err := m.exec(ctx, bin, "pg-drop", appKey)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "not installed") || strings.Contains(msg, "not running") {
			return ErrPostgresMissing
		}
		return fmt.Errorf("drop postgres database: %w: %s", err, msg)
	}
	return nil
}
