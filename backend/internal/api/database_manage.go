package api

// Managing a project's PostgreSQL database: backup, restore, password change
// and moving it from an outside service into the server's PostgreSQL. Owner
// only. Long work runs as a background job that the dashboard polls, because
// it can outlast the server's write timeout.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/pgtool"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

const (
	dbJobTimeout  = 30 * time.Minute
	dbBackupsKept = 7
	moveFile      = "pindah.json"

	// Kinds of backup file. Only those of the local database can be restored.
	backupLocal         = "lokal"
	backupExternal      = "luar"
	backupBeforeRestore = "sebelum-restore"
	backupBeforeMove    = "sebelum-pindah"
)

var backupName = regexp.MustCompile(`^(\d{8}T\d{6})(\.\d{3})?Z-(lokal|luar|sebelum-restore|sebelum-pindah)\.dump$`)

// dbOps are the programs and connections behind a job; tests replace them.
type dbOps struct {
	pick        func(major int) (int, bool)
	serverMajor func(context.Context, dbinfo.Target) (int, error)
	dump        func(context.Context, int, dbinfo.Target, string) error
	restore     func(context.Context, int, dbinfo.Target, string) error
	copy        func(context.Context, int, dbinfo.Target, dbinfo.Target) error
	rowCounts   func(context.Context, dbinfo.Target) (map[string]int64, error)
	empty       func(context.Context, dbinfo.Target) error
	// answers waits for the restarted app.
	answers func(ctx context.Context, port int, path string) error
}

var realDBOps = dbOps{
	pick: pgtool.Pick, serverMajor: pgtool.ServerMajor, dump: pgtool.Dump, restore: pgtool.Restore,
	copy: pgtool.Copy, rowCounts: pgtool.RowCounts, empty: pgtool.Empty, answers: waitAnswering,
}

func (s *Server) dbOps() dbOps {
	if s.pg != nil {
		return *s.pg
	}
	return realDBOps
}

// dbJob is the last (or running) piece of work on a project's database.
type dbJob struct {
	Action    string    `json:"action"`
	State     string    `json:"state"` // running, done or failed
	Message   string    `json:"message"`
	StartedAt time.Time `json:"started_at"`
}

// envEntry is one decrypted environment variable.
type envEntry struct {
	Key   string `json:"key"`
	Scope string `json:"scope"`
	Value string `json:"value"`
}

func (s *Server) projectEnv(ctx context.Context, projectID string) ([]envEntry, error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]envEntry, 0, len(vars))
	for _, v := range vars {
		plain, err := crypto.DecryptAESGCM(s.MasterKey, v.Ciphertext)
		if err != nil {
			return nil, fmt.Errorf("variable %s cannot be read: %w", v.Key, err)
		}
		out = append(out, envEntry{Key: v.Key, Scope: v.Scope, Value: string(plain)})
	}
	return out, nil
}

func (s *Server) setEnv(ctx context.Context, projectID string, v envEntry) error {
	ct, err := crypto.EncryptAESGCM(s.MasterKey, []byte(v.Value))
	if err != nil {
		return err
	}
	evID, err := crypto.RandomHex(8)
	if err != nil {
		return err
	}
	return s.Store.UpsertEnvVar(ctx, &models.EnvVar{
		ID: "env_" + evID, ProjectID: projectID, Key: v.Key, Scope: v.Scope,
		Ciphertext: ct, KeyVersion: 1, MaskedVal: crypto.MaskSecret(v.Value), UpdatedAt: time.Now().UTC(),
	})
}

// projectPostgres sorts the PostgreSQL databases the running app is set up
// with: ours is the one ARVEDEPLOY made for it on this server.
type projectPostgres struct {
	ours     *dbinfo.Target
	external []dbinfo.Target
}

func postgresTargets(projectID string, env []envEntry) projectPostgres {
	runtimeVars := map[string]string{}
	for _, v := range env {
		if v.Scope == "runtime" {
			runtimeVars[v.Key] = v.Value
		}
	}
	name := "arv_" + dbName(projectID)
	var p projectPostgres
	for _, t := range dbinfo.Detect(runtimeVars) {
		if t.Engine != dbinfo.EnginePostgres {
			continue
		}
		switch {
		case !t.Local():
			p.external = append(p.external, t)
		case t.Name == name && t.User == name:
			t := t
			p.ours = &t
		}
	}
	return p
}

// current is the database a backup reads: the outside one while the app still
// names one, else the local one.
func (p projectPostgres) current() (*dbinfo.Target, string) {
	if len(p.external) > 0 {
		return &p.external[0], backupExternal
	}
	return p.ours, backupLocal
}

func (s *Server) backupDir(projectID string) string {
	return filepath.Join(s.Cfg.DataDir, "db-backups", runtime.AppKey(projectID))
}

type backupInfo struct {
	File      string    `json:"file"`
	Kind      string    `json:"kind"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Server) listBackups(projectID string) ([]backupInfo, error) {
	entries, err := os.ReadDir(s.backupDir(projectID))
	if errors.Is(err, fs.ErrNotExist) {
		return []backupInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []backupInfo{}
	for _, e := range entries {
		m := backupName.FindStringSubmatch(e.Name())
		info, err := e.Info()
		if m == nil || err != nil || !info.Mode().IsRegular() {
			continue
		}
		at, err := time.Parse("20060102T150405", m[1])
		if err != nil {
			continue
		}
		out = append(out, backupInfo{File: e.Name(), Kind: m[3], SizeBytes: info.Size(), CreatedAt: at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File > out[j].File }) // newest first
	return out, nil
}

// newBackup dumps t and drops the oldest dumps beyond dbBackupsKept. keep is
// a file that must survive (the one being restored).
func (s *Server) newBackup(ctx context.Context, projectID string, t dbinfo.Target, kind, keep string) (string, error) {
	ops := s.dbOps()
	major, err := ops.serverMajor(ctx, t)
	if err != nil {
		return "", fmt.Errorf("database tidak bisa dihubungi: %w", redact(err, t))
	}
	client, ok := ops.pick(major)
	if !ok {
		return "", clientMissing(major)
	}
	dir := s.backupDir(projectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := time.Now().UTC().Format("20060102T150405.000") + "Z-" + kind + ".dump"
	if err := ops.dump(ctx, client, t, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	list, err := s.listBackups(projectID)
	if err != nil {
		return name, nil
	}
	for i, b := range list {
		if i >= dbBackupsKept && b.File != keep {
			_ = os.Remove(filepath.Join(dir, b.File))
		}
	}
	return name, nil
}

func clientMissing(major int) error {
	return fmt.Errorf("database ini memakai PostgreSQL %d; pasang dulu PostgreSQL client dari menu Toolchain", major)
}

// redact removes a password a driver error may repeat.
func redact(err error, targets ...dbinfo.Target) error {
	msg := err.Error()
	for _, t := range targets {
		if t.Password != "" {
			msg = strings.ReplaceAll(msg, t.Password, "***")
		}
	}
	return errors.New(msg)
}

// holdApp stops the app, so nothing writes while its database changes, and
// pauses the project so the worker does not start it again. resume starts it
// with the variables as they are then, and checks that it answers. The caller
// holds the project's traffic lock.
func (s *Server) holdApp(ctx context.Context, proj *models.Project) (resume func(context.Context) error, err error) {
	nothing := func(context.Context) error { return nil }
	if s.Runtime == nil || s.Switcher == nil || !proj.Preset.IsNative() || proj.Status == "paused" || proj.Status == "archived" {
		return nothing, nil
	}
	rel, err := s.Store.GetActiveRelease(ctx, proj.ID)
	if err != nil {
		return nothing, nil // never deployed: nothing runs
	}
	status := proj.Status
	setStatus := func(ctx context.Context, v string) error {
		p, err := s.Store.GetProject(ctx, proj.ID)
		if err != nil {
			return err
		}
		p.Status, p.UpdatedAt = v, time.Now().UTC()
		return s.Store.UpdateProject(ctx, p)
	}
	if err := setStatus(ctx, "paused"); err != nil {
		return nil, fmt.Errorf("gagal menjeda project: %w", err)
	}
	if err := s.Runtime.StopReleaseProcess(proj.ID, rel.ID); err != nil {
		_ = setStatus(ctx, status)
		return nil, fmt.Errorf("gagal menghentikan aplikasi: %w", err)
	}
	return func(ctx context.Context) error {
		if err := setStatus(ctx, "active"); err != nil {
			return err
		}
		_ = s.Runtime.StopReleaseProcess(proj.ID, rel.ID) // a retry after a failed start
		if err := s.startRelease(ctx, proj, rel); err != nil {
			return fmt.Errorf("aplikasi gagal dijalankan: %w", err)
		}
		return s.dbOps().answers(ctx, rel.Port, proj.HealthCheckPath)
	}, nil
}

// waitAnswering waits until the app answers its health check without a server
// error.
func waitAnswering(ctx context.Context, port int, path string) error {
	if port <= 0 {
		return nil
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + path
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	deadline := time.Now().Add(45 * time.Second)
	last := "tidak ada jawaban"
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode < 500 {
				return nil
			}
			last = res.Status
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("aplikasi tidak menjawab di %s (%s)", path, last)
}

// startDBJob runs work in the background with the project's traffic lock
// held, so no deploy or restart happens meanwhile. One job per project.
func (s *Server) startDBJob(w http.ResponseWriter, projectID, actorID, action string, work func(context.Context, *models.Project) (string, error)) {
	s.dbJobMu.Lock()
	if j := s.dbJobs[projectID]; j != nil && j.State == "running" {
		s.dbJobMu.Unlock()
		writeError(w, http.StatusConflict, "another database job is still running for this project")
		return
	}
	if s.dbJobs == nil {
		s.dbJobs = map[string]*dbJob{}
	}
	job := &dbJob{Action: action, State: "running", StartedAt: time.Now().UTC()}
	s.dbJobs[projectID] = job
	s.dbJobMu.Unlock()

	s.dbJobWait.Add(1)
	go func() {
		defer s.dbJobWait.Done()
		ctx, cancel := context.WithTimeout(context.Background(), dbJobTimeout)
		defer cancel()
		message, err := func() (string, error) {
			unlock, err := s.Store.LockProjectTraffic(ctx, projectID)
			if err != nil {
				return "", errors.New("project sedang sibuk (ada deploy berjalan?), coba lagi")
			}
			defer unlock()
			proj, err := s.Store.GetProject(ctx, projectID)
			if err != nil {
				return "", errors.New("project tidak ditemukan")
			}
			// A deploy starts its new process before it takes the lock, so it
			// could keep the variables from before this job.
			if action != "backup" {
				if err := s.noDeployRunning(ctx, projectID); err != nil {
					return "", err
				}
			}
			return work(ctx, proj)
		}()

		s.dbJobMu.Lock()
		job.State, job.Message = "done", message
		if err != nil {
			job.State, job.Message = "failed", err.Error()
		}
		result := job.State
		s.dbJobMu.Unlock()
		if err != nil {
			s.Logger.Warn("database job failed", "project", projectID, "action", action, "error", err)
		}
		audID, _ := crypto.RandomHex(8)
		_ = s.Store.RecordAudit(context.Background(), &models.AuditLog{
			ID: "aud_" + audID, ActorID: actorID, Action: "database." + action, ResourceType: "project",
			ResourceID: projectID, MetadataJSON: fmt.Sprintf(`{"result":%q}`, result), CreatedAt: time.Now().UTC(),
		})
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "running"})
}

func (s *Server) noDeployRunning(ctx context.Context, projectID string) error {
	deps, err := s.Store.ListDeployments(ctx, projectID)
	if err != nil {
		return err
	}
	for _, d := range deps {
		if !isTerminalDeployment(d.Status) {
			return errors.New("masih ada deploy yang antre atau berjalan; tunggu selesai atau hentikan dulu")
		}
	}
	return nil
}

// ownerProject checks that the caller owns the server and the project exists.
func (s *Server) ownerProject(w http.ResponseWriter, r *http.Request) (projectID, actorID string, ok bool) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, "only the server owner can manage databases")
		return "", "", false
	}
	id := r.PathValue("id")
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return "", "", false
	}
	return id, actorID, true
}

type externalInfo struct {
	Host      string   `json:"host"`
	Provider  string   `json:"provider"`
	Name      string   `json:"name"`
	Variables []string `json:"variables"`
}

// handleDatabaseManage reports what can be done with the project's database.
// It only reads files and variables; no database is contacted.
func (s *Server) handleDatabaseManage(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	env, err := s.projectEnv(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read project environment")
		return
	}
	backups, err := s.listBackups(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list backups")
		return
	}
	p := postgresTargets(id, env)
	out := map[string]any{"local": p.ours != nil, "database": "arv_" + dbName(id), "backups": backups, "external": nil, "moved": nil, "job": nil}
	if len(p.external) > 0 {
		t := p.external[0]
		out["external"] = externalInfo{Host: t.Host, Provider: t.Provider(), Name: t.Name, Variables: t.Variables}
	}
	if m, err := s.readMove(id); err == nil {
		out["moved"] = map[string]any{"from": m.From, "at": m.At}
	}
	s.dbJobMu.Lock()
	if j := s.dbJobs[id]; j != nil {
		out["job"] = *j
	}
	s.dbJobMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	s.startDBJob(w, id, actor, "backup", func(ctx context.Context, _ *models.Project) (string, error) {
		env, err := s.projectEnv(ctx, id)
		if err != nil {
			return "", err
		}
		t, kind := postgresTargets(id, env).current()
		if t == nil {
			return "", errors.New("project ini belum punya database PostgreSQL")
		}
		name, err := s.newBackup(ctx, id, *t, kind, "")
		if err != nil {
			return "", err
		}
		return "Cadangan " + name + " tersimpan.", nil
	})
}

func (s *Server) handleDatabaseRestore(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	var req struct {
		File string `json:"file"`
	}
	if err := decodeJSON(r, &req, 1<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	m := backupName.FindStringSubmatch(req.File)
	if m == nil {
		writeError(w, http.StatusBadRequest, "unknown backup file")
		return
	}
	if m[3] == backupExternal {
		writeError(w, http.StatusBadRequest, "a backup of an outside database can only be downloaded")
		return
	}
	path := filepath.Join(s.backupDir(id), req.File)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	s.startDBJob(w, id, actor, "restore", func(ctx context.Context, proj *models.Project) (string, error) {
		env, err := s.projectEnv(ctx, id)
		if err != nil {
			return "", err
		}
		p := postgresTargets(id, env)
		if p.ours == nil || len(p.external) > 0 {
			return "", errors.New("pemulihan hanya untuk aplikasi yang memakai database di server ini")
		}
		ops := s.dbOps()
		major, err := ops.serverMajor(ctx, *p.ours)
		if err != nil {
			return "", fmt.Errorf("database tidak bisa dihubungi: %w", redact(err, *p.ours))
		}
		client, ok := ops.pick(major)
		if !ok {
			return "", clientMissing(major)
		}
		resume, err := s.holdApp(ctx, proj)
		if err != nil {
			return "", err
		}
		safety, err := s.newBackup(ctx, id, *p.ours, backupBeforeRestore, req.File)
		if err == nil {
			err = ops.restore(ctx, client, *p.ours, path)
		}
		if startErr := resume(context.WithoutCancel(ctx)); startErr != nil && err == nil {
			return "", fmt.Errorf("data sudah dipulihkan, tetapi %w (data sebelum pemulihan ada di %s)", startErr, safety)
		}
		if err != nil {
			return "", fmt.Errorf("tidak ada yang berubah: %w", err)
		}
		return "Database dipulihkan dari " + req.File + ". Data sebelumnya disimpan di " + safety + ".", nil
	})
}

// handleDatabasePassword gives the project's local database a new password,
// writes it into the variables that held the old one and restarts the app.
func (s *Server) handleDatabasePassword(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	if s.Toolchains == nil {
		writeError(w, http.StatusNotImplemented, "database tools are not available on this server")
		return
	}
	s.startDBJob(w, id, actor, "password", func(ctx context.Context, proj *models.Project) (string, error) {
		env, err := s.projectEnv(ctx, id)
		if err != nil {
			return "", err
		}
		p := postgresTargets(id, env)
		if p.ours == nil || p.ours.Password == "" {
			return "", errors.New("aplikasi tidak memakai database buatan ARVEDEPLOY")
		}
		old := p.ours.Password
		resume, err := s.holdApp(ctx, proj)
		if err != nil {
			return "", err
		}
		changeErr := func() error {
			creds, err := s.Toolchains.CreatePostgresDatabase(ctx, runtime.AppKey(id))
			if err != nil {
				return err
			}
			for _, v := range env {
				if strings.Contains(v.Value, old) {
					v.Value = strings.ReplaceAll(v.Value, old, creds.Password)
					if err := s.setEnv(ctx, id, v); err != nil {
						return fmt.Errorf("gagal menyimpan %s (ganti password sekali lagi): %w", v.Key, err)
					}
				}
			}
			return nil
		}()
		startErr := resume(context.WithoutCancel(ctx))
		if changeErr != nil {
			return "", changeErr
		}
		if startErr != nil {
			return "", fmt.Errorf("password sudah diganti, tetapi %w", startErr)
		}
		return "Password database sudah diganti.", nil
	})
}

// localURL is the address of the project's database on this server.
func localURL(t dbinfo.Target) string {
	return (&url.URL{
		Scheme: "postgres", User: url.UserPassword(t.User, t.Password),
		Host: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), Path: "/" + t.Name, RawQuery: "sslmode=disable",
	}).String()
}

// switchedEnv returns the variables to write so the app uses local instead of
// the outside database ext, and their values before. A variable is rewritten
// in every scope where it holds the same value as the running app's.
func switchedEnv(env []envEntry, ext, local dbinfo.Target) (next, before []envEntry, added []envEntry) {
	values := map[string]string{}
	for _, key := range ext.Variables {
		switch key {
		case "DATABASE_URL", "DB_DSN", "DB_URL":
			values[key] = localURL(local)
		case "DB_HOST":
			values[key] = local.Host
		case "DB_DATABASE", "DB_NAME":
			values[key] = local.Name
		case "DB_USERNAME", "DB_USER":
			values[key] = local.User
		case "DB_PASSWORD", "DB_PASS":
			values[key] = local.Password
		}
	}
	running := map[string]string{}
	for _, v := range env {
		if v.Scope == "runtime" {
			running[v.Key] = v.Value
		}
	}
	if slices.Contains(ext.Variables, "DB_HOST") {
		// DB_* style: the port and the TLS mode have to fit the local server.
		if _, ok := running["DB_PORT"]; ok || local.Port != 5432 {
			values["DB_PORT"] = strconv.Itoa(local.Port)
		}
		if _, ok := running["DB_SSLMODE"]; ok {
			values["DB_SSLMODE"] = "disable"
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, ok := running[key]; !ok {
			v := envEntry{Key: key, Scope: "runtime", Value: values[key]}
			next, added = append(next, v), append(added, v)
			continue
		}
		for _, v := range env {
			if v.Key == key && v.Value == running[key] {
				before = append(before, v)
				next = append(next, envEntry{Key: key, Scope: v.Scope, Value: values[key]})
			}
		}
	}
	return next, before, added
}

// moveRecord remembers the variables from before a move, so it can be undone.
// The values are encrypted with the master key.
type moveRecord struct {
	At     time.Time `json:"at"`
	From   string    `json:"from"`
	Secret []byte    `json:"secret"`
}

type moveSecret struct {
	Before []envEntry `json:"before"`
	Added  []envEntry `json:"added"`
}

func (s *Server) readMove(projectID string) (*moveRecord, error) {
	raw, err := os.ReadFile(filepath.Join(s.backupDir(projectID), moveFile))
	if err != nil {
		return nil, err
	}
	var m moveRecord
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Server) writeMove(projectID, from string, secret moveSecret) error {
	plain, err := json.Marshal(secret)
	if err != nil {
		return err
	}
	ct, err := crypto.EncryptAESGCM(s.MasterKey, plain)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(moveRecord{At: time.Now().UTC(), From: from, Secret: ct})
	if err != nil {
		return err
	}
	dir := s.backupDir(projectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, moveFile), raw, 0o600)
}

// restoreEnv writes back the variables from before a move.
func (s *Server) restoreEnv(ctx context.Context, projectID string, secret moveSecret) error {
	for _, v := range secret.Added {
		if err := s.Store.DeleteEnvVar(ctx, projectID, v.Key, v.Scope); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	for _, v := range secret.Before {
		if err := s.setEnv(ctx, projectID, v); err != nil {
			return err
		}
	}
	return nil
}

// handleDatabaseMove copies the app's outside PostgreSQL database into the
// server's PostgreSQL and points the app at the copy. The outside database is
// only read. On any failure the app keeps using it.
func (s *Server) handleDatabaseMove(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	var req struct {
		Replace bool `json:"replace"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req, 1<<10); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if s.Toolchains == nil {
		writeError(w, http.StatusNotImplemented, "database tools are not available on this server")
		return
	}
	s.startDBJob(w, id, actor, "move", func(ctx context.Context, proj *models.Project) (string, error) {
		return s.moveDatabase(ctx, proj, req.Replace)
	})
}

func (s *Server) moveDatabase(ctx context.Context, proj *models.Project, replace bool) (string, error) {
	env, err := s.projectEnv(ctx, proj.ID)
	if err != nil {
		return "", err
	}
	p := postgresTargets(proj.ID, env)
	switch len(p.external) {
	case 0:
		return "", errors.New("project ini tidak memakai database PostgreSQL luar")
	case 1:
	default:
		return "", errors.New("Environment menyebut lebih dari satu database luar; sisakan yang dipakai aplikasi")
	}
	ext, ops := p.external[0], s.dbOps()
	major, err := ops.serverMajor(ctx, ext)
	if err != nil {
		return "", fmt.Errorf("database luar tidak bisa dihubungi: %w", redact(err, ext))
	}
	client, ok := ops.pick(major)
	if !ok {
		return "", clientMissing(major)
	}

	var local dbinfo.Target
	if p.ours != nil && p.ours.Password != "" {
		local = *p.ours // a password reset would break the variable that uses it
	} else {
		creds, err := s.Toolchains.CreatePostgresDatabase(ctx, runtime.AppKey(proj.ID))
		if err != nil {
			return "", err
		}
		local = dbinfo.Target{Engine: dbinfo.EnginePostgres, Host: creds.Host, Port: creds.Port,
			Name: creds.Database, User: creds.Username, Password: creds.Password}
	}
	local.TLS = "disable"
	existing, err := ops.rowCounts(ctx, local)
	if err != nil {
		return "", fmt.Errorf("database lokal tidak bisa dihubungi: %w", redact(err, local))
	}
	if len(existing) > 0 && !replace {
		return "", fmt.Errorf("database di server ini sudah berisi %d tabel; centang \"Timpa isi database lokal\" untuk menggantinya (dicadangkan dulu)", len(existing))
	}

	resume, err := s.holdApp(ctx, proj)
	if err != nil {
		return "", err
	}
	// From here the app is stopped: every way out starts it again.
	plain := context.WithoutCancel(ctx)
	back := func(cause error) (string, error) {
		if err := resume(plain); err != nil {
			return "", fmt.Errorf("%w. Aplikasi tetap diarahkan ke database lama, tetapi %v", cause, err)
		}
		return "", fmt.Errorf("aplikasi tetap memakai database lama: %w", cause)
	}
	if len(existing) > 0 {
		if _, err := s.newBackup(ctx, proj.ID, local, backupBeforeMove, ""); err != nil {
			return back(fmt.Errorf("gagal mencadangkan database lokal: %w", err))
		}
		if err := ops.empty(ctx, local); err != nil {
			return back(fmt.Errorf("gagal mengosongkan database lokal: %w", redact(err, local)))
		}
	}
	if err := ops.copy(ctx, client, ext, local); err != nil {
		return back(err)
	}
	// The local database was empty before the copy, so a failed move may
	// clear it again; a retry then starts clean.
	discard := func(cause error) (string, error) {
		if err := ops.empty(plain, local); err != nil {
			s.Logger.Warn("move database: clear the copy", "project", proj.ID, "error", redact(err, local))
		}
		return back(cause)
	}
	want, err := ops.rowCounts(ctx, ext)
	if err != nil {
		return discard(fmt.Errorf("gagal menghitung database lama: %w", redact(err, ext)))
	}
	got, err := ops.rowCounts(ctx, local)
	if err != nil {
		return discard(fmt.Errorf("gagal menghitung salinan: %w", redact(err, local)))
	}
	if !maps.Equal(want, got) {
		return discard(errors.New("jumlah baris salinan tidak sama: masih ada yang menulis ke database lama (hentikan dulu, lalu coba lagi)"))
	}

	if err := s.noDeployRunning(ctx, proj.ID); err != nil {
		return discard(err)
	}
	next, before, added := switchedEnv(env, ext, local)
	secret := moveSecret{Before: before, Added: added}
	if err := s.writeMove(proj.ID, ext.Host, secret); err != nil {
		return discard(fmt.Errorf("gagal menyimpan variabel lama: %w", err))
	}
	undo := func(cause error) (string, error) {
		if err := s.restoreEnv(plain, proj.ID, secret); err != nil {
			return "", fmt.Errorf("%v. Mengembalikan variabel lama juga gagal, pakai \"Kembali ke database lama\": %w", cause, err)
		}
		_ = os.Remove(filepath.Join(s.backupDir(proj.ID), moveFile))
		return discard(cause)
	}
	for _, v := range next {
		if err := s.setEnv(ctx, proj.ID, v); err != nil {
			return undo(fmt.Errorf("gagal menyimpan %s: %w", v.Key, err))
		}
	}
	if err := resume(plain); err != nil {
		return undo(fmt.Errorf("dengan database lokal, %w", err))
	}
	rows := int64(0)
	for _, n := range got {
		rows += n
	}
	return fmt.Sprintf("Pindah selesai: %d tabel, %d baris, dari %s. Database lama tidak diubah.", len(got), rows, ext.Host), nil
}

// handleDatabaseMoveUndo points the app back at the outside database. Data
// written since the move stays in the local database only.
func (s *Server) handleDatabaseMoveUndo(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	m, err := s.readMove(id)
	if err != nil {
		writeError(w, http.StatusConflict, "there is no move to undo")
		return
	}
	s.startDBJob(w, id, actor, "move_undo", func(ctx context.Context, proj *models.Project) (string, error) {
		plain, err := crypto.DecryptAESGCM(s.MasterKey, m.Secret)
		if err != nil {
			return "", errors.New("variabel lama tidak bisa dibaca")
		}
		var secret moveSecret
		if err := json.Unmarshal(plain, &secret); err != nil {
			return "", err
		}
		resume, err := s.holdApp(ctx, proj)
		if err != nil {
			return "", err
		}
		err = s.restoreEnv(ctx, id, secret)
		if startErr := resume(context.WithoutCancel(ctx)); startErr != nil && err == nil {
			return "", fmt.Errorf("variabel lama sudah dikembalikan, tetapi %w", startErr)
		}
		if err != nil {
			return "", err
		}
		_ = os.Remove(filepath.Join(s.backupDir(id), moveFile))
		return "Aplikasi memakai " + m.From + " lagi.", nil
	})
}

func (s *Server) handleDatabaseBackupDownload(w http.ResponseWriter, r *http.Request) {
	id, actor, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	name := r.PathValue("file")
	if !backupName.MatchString(name) {
		writeError(w, http.StatusBadRequest, "unknown backup file")
		return
	}
	f, err := os.Open(filepath.Join(s.backupDir(id), name))
	if err != nil {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actor, Action: "database.download", ResourceType: "project",
		ResourceID: id, MetadataJSON: fmt.Sprintf(`{"file":%q}`, name), CreatedAt: time.Now().UTC(),
	})
	// A large dump outlasts the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Hour))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+"-"+name))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

func (s *Server) handleDatabaseBackupDelete(w http.ResponseWriter, r *http.Request) {
	id, _, ok := s.ownerProject(w, r)
	if !ok {
		return
	}
	name := r.PathValue("file")
	if !backupName.MatchString(name) {
		writeError(w, http.StatusBadRequest, "unknown backup file")
		return
	}
	if err := os.Remove(filepath.Join(s.backupDir(id), name)); err != nil {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
