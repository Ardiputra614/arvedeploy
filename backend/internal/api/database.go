package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

// projectDatabaseProvisioned reports whether the project's runtime
// DB_DATABASE is the database ARVEDEPLOY creates for it (arv_<key>), so a
// second request does not reset a password that is in use. Names starting
// with ARVEDEPLOY_ are reserved by the runtime, so no marker variable is
// stored; DB_DATABASE is written last and completes the set.
func (s *Server) projectDatabaseProvisioned(ctx context.Context, projectID string) (bool, error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return false, err
	}
	for _, v := range vars {
		if v.Key != "DB_DATABASE" || v.Scope != "runtime" {
			continue
		}
		plain, err := crypto.DecryptAESGCM(s.MasterKey, v.Ciphertext)
		if err != nil {
			return false, err
		}
		return string(plain) == "arv_"+dbName(projectID), nil
	}
	return false, nil
}

// projectDatabaseURL returns the project's runtime DATABASE_URL, if set,
// and whether it is the PostgreSQL database ARVEDEPLOY created for it.
func (s *Server) projectDatabaseURL(ctx context.Context, projectID string) (set, ours bool, err error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return false, false, err
	}
	for _, v := range vars {
		if v.Key != "DATABASE_URL" || v.Scope != "runtime" {
			continue
		}
		plain, err := crypto.DecryptAESGCM(s.MasterKey, v.Ciphertext)
		if err != nil {
			return true, false, err
		}
		u, perr := url.Parse(string(plain))
		name := "arv_" + dbName(projectID)
		ours := perr == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") &&
			u.User != nil && u.User.Username() == name && u.Path == "/"+name
		return true, ours, nil
	}
	return false, false, nil
}

// projectPostgresProvisioned reports whether the app uses the PostgreSQL
// database ARVEDEPLOY created for it, whichever variable names it (a moved
// database may be in DB_DSN or DB_* instead of DATABASE_URL).
func (s *Server) projectPostgresProvisioned(ctx context.Context, projectID string) (bool, error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return false, err
	}
	var env []envEntry
	for _, v := range vars {
		// An unreadable variable says nothing about the database.
		if plain, err := crypto.DecryptAESGCM(s.MasterKey, v.Ciphertext); err == nil {
			env = append(env, envEntry{Key: v.Key, Scope: v.Scope, Value: string(plain)})
		}
	}
	return postgresTargets(projectID, env).ours != nil, nil
}

// handleGetProjectDatabase reports which databases ARVEDEPLOY created for the
// project and which database servers are available. Nothing is created or
// installed by reading it.
func (s *Server) handleGetProjectDatabase(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectRead, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	mariadb, err := s.projectDatabaseProvisioned(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read project environment")
		return
	}
	urlSet, _, err := s.projectDatabaseURL(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read project environment")
		return
	}
	postgres, err := s.projectPostgresProvisioned(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read project environment")
		return
	}
	mariadbServer := "unavailable"
	if s.Toolchains != nil {
		mariadbServer = "missing"
		if list, err := s.Toolchains.Status(r.Context()); err == nil {
			for _, t := range list {
				if t.Name != "mariadb" {
					continue
				}
				switch {
				case t.State == "installing":
					mariadbServer = "installing"
				case t.Installed && strings.Contains(t.Version, "(running)"):
					mariadbServer = "ready"
				case t.Installed:
					mariadbServer = "stopped"
				}
			}
		}
	}
	// ARVEDEPLOY itself runs on the server's PostgreSQL.
	postgresServer := "unavailable"
	if s.Toolchains != nil && s.Cfg != nil && strings.TrimSpace(s.Cfg.DatabaseDSN) != "" {
		postgresServer = "ready"
	}
	name := "arv_" + dbName(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"database": name,
		"mariadb":  map[string]any{"created": mariadb, "server": mariadbServer},
		"postgres": map[string]any{"created": postgres, "server": postgresServer, "database_url_taken": urlSet && !postgres},
	})
}

func dbName(projectID string) string {
	key := runtime.AppKey(projectID)
	out := make([]byte, 0, len(key))
	for i := 0; i < len(key); i++ {
		if key[i] == '-' {
			out = append(out, '_')
		} else {
			out = append(out, key[i])
		}
	}
	return string(out)
}

// handleProvisionDatabase creates a database and user for the project, only
// when someone asks for it, in the engine they chose:
//
//   - "mariadb" (default): needs MariaDB installed from the Toolchain page;
//     it is never installed from here. Stores DB_CONNECTION, DB_HOST,
//     DB_PORT, DB_DATABASE, DB_USERNAME and DB_PASSWORD.
//   - "postgres": a database owned by its own login role in the server's
//     PostgreSQL. Stores DATABASE_URL, and refuses when the project already
//     has a DATABASE_URL of its own.
//
// Values are stored as encrypted runtime environment variables; redeploy to
// apply them.
func (s *Server) handleProvisionDatabase(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermEnvManage, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req struct {
		Engine string `json:"engine"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &req, 1<<10); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	engine := strings.ToLower(strings.TrimSpace(req.Engine))
	if engine == "" || engine == "mysql" {
		engine = "mariadb"
	}
	if engine == "postgresql" {
		engine = "postgres"
	}
	if engine != "mariadb" && engine != "postgres" {
		writeError(w, http.StatusBadRequest, "engine must be mariadb or postgres")
		return
	}
	if s.Toolchains == nil {
		writeError(w, http.StatusNotImplemented, "database provisioning is not available on this server")
		return
	}
	name := "arv_" + dbName(id)

	var values []struct{ key, value string }
	var creds *toolchain.DBCredentials
	if engine == "mariadb" {
		if ok, err := s.projectDatabaseProvisioned(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		} else if ok {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ready", "engine": engine, "database": name})
			return
		}
		ready, err := s.Toolchains.DatabaseServerReady(r.Context())
		if err != nil {
			s.Logger.Warn("database server status failed", "error", err)
			writeError(w, http.StatusBadGateway, "could not read database server status")
			return
		}
		if !ready {
			writeError(w, http.StatusConflict, "MariaDB is not installed or not running on this server; install it from the Toolchain page first")
			return
		}
		creds, err = s.Toolchains.CreateDatabase(r.Context(), runtime.AppKey(id))
		if errors.Is(err, toolchain.ErrDatabaseServerMissing) {
			writeError(w, http.StatusConflict, "MariaDB is not installed or not running on this server; install it from the Toolchain page first")
			return
		}
		if err != nil {
			s.Logger.Error("create project database failed", "project", id, "error", err)
			writeError(w, http.StatusBadGateway, "could not create the database")
			return
		}
		values = []struct{ key, value string }{
			{"DB_CONNECTION", "mysql"},
			{"DB_HOST", creds.Host},
			{"DB_PORT", strconv.Itoa(creds.Port)},
			{"DB_USERNAME", creds.Username},
			{"DB_PASSWORD", creds.Password},
			// Written last: it marks the set above as complete.
			{"DB_DATABASE", creds.Database},
		}
	} else {
		set, _, err := s.projectDatabaseURL(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		}
		ours, err := s.projectPostgresProvisioned(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		}
		if ours {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ready", "engine": engine, "database": name})
			return
		}
		if set {
			writeError(w, http.StatusConflict, "this project already has its own DATABASE_URL; delete it in the Environment tab first if you want a database from ARVEDEPLOY")
			return
		}
		creds, err = s.Toolchains.CreatePostgresDatabase(r.Context(), runtime.AppKey(id))
		if errors.Is(err, toolchain.ErrPostgresMissing) {
			writeError(w, http.StatusConflict, "PostgreSQL is not running on this server")
			return
		}
		if err != nil {
			s.Logger.Error("create project postgres database failed", "project", id, "error", err)
			writeError(w, http.StatusBadGateway, "could not create the database")
			return
		}
		dsn := (&url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword(creds.Username, creds.Password),
			Host:     net.JoinHostPort(creds.Host, strconv.Itoa(creds.Port)),
			Path:     "/" + creds.Database,
			RawQuery: "sslmode=disable",
		}).String()
		values = []struct{ key, value string }{{"DATABASE_URL", dsn}}
	}

	now := time.Now().UTC()
	for _, v := range values {
		ct, err := crypto.EncryptAESGCM(s.MasterKey, []byte(v.value))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "encryption failed")
			return
		}
		evID, _ := crypto.RandomHex(8)
		if err := s.Store.UpsertEnvVar(r.Context(), &models.EnvVar{
			ID: "env_" + evID, ProjectID: id, Key: v.key, Scope: "runtime",
			Ciphertext: ct, KeyVersion: 1, MaskedVal: crypto.MaskSecret(v.value), UpdatedAt: now,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save database variables")
			return
		}
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "database.create",
		ResourceType: "project", ResourceID: id,
		MetadataJSON: fmt.Sprintf(`{"engine":%q,"database":%q}`, engine, creds.Database), CreatedAt: now,
	})
	writeJSON(w, http.StatusCreated, map[string]string{
		"status": "ready", "engine": engine, "database": creds.Database, "username": creds.Username, "host": creds.Host,
	})
}
