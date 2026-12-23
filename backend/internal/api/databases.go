package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

const (
	databaseListTimeout = 25 * time.Second // below the server's write timeout
	databaseParallel    = 4
)

type databaseEntry struct {
	ProjectID   string   `json:"project_id"`
	ProjectName string   `json:"project_name"`
	Engine      string   `json:"engine"`   // postgres, mariadb, sqlite or ""
	Location    string   `json:"location"` // server (this VPS) or external
	Provider    string   `json:"provider,omitempty"`
	Host        string   `json:"host,omitempty"`
	Name        string   `json:"name,omitempty"`
	Variables   []string `json:"variables"`
	SizeBytes   *int64   `json:"size_bytes"`
	Status      string   `json:"status"`
}

// handleListDatabases lists the databases the projects' runtime variables
// point at, with size and status. Owner only, and read-only: nothing is
// created or changed, and no password is returned.
func (s *Server) handleListDatabases(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermServerManage, ""); err != nil {
		writeError(w, http.StatusForbidden, "only the server owner can see the databases")
		return
	}
	projects, err := s.Store.ListProjects(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list projects")
		return
	}

	entries := []databaseEntry{}
	targets := []dbinfo.Target{}
	without, unreadable := []string{}, []string{}
	for _, p := range projects {
		if !p.Preset.IsNative() {
			continue // static sites have no running app, so no database
		}
		vars, err := s.Store.ListEnvVars(r.Context(), p.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		}
		env := map[string]string{}
		broken := false
		for _, v := range vars {
			if v.Scope != "runtime" {
				continue
			}
			plain, err := crypto.DecryptAESGCM(s.MasterKey, v.Ciphertext)
			if err != nil {
				s.Logger.Warn("list databases: unreadable variable", "project", p.ID, "key", v.Key)
				broken = true
				continue
			}
			env[v.Key] = string(plain)
		}
		if broken {
			unreadable = append(unreadable, p.Name)
		}
		found := dbinfo.Detect(env)
		if len(found) == 0 {
			without = append(without, p.Name)
			continue
		}
		for _, t := range found {
			e := databaseEntry{
				ProjectID: p.ID, ProjectName: p.Name, Engine: t.Engine,
				Name: t.Name, Variables: t.Variables, Status: dbinfo.StatusUnchecked,
			}
			if t.Host != "" {
				e.Host, e.Provider = t.Host, t.Provider()
				e.Location = "external"
				if t.Local() {
					e.Location = "server"
				}
			} else if t.Engine == dbinfo.EngineSQLite {
				e.Location = "server"
			}
			entries = append(entries, e)
			targets = append(targets, t)
		}
	}

	s.inspectDatabases(r.Context(), entries, targets)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"databases": entries, "without_database": without, "unreadable": unreadable,
	})
}

// inspectDatabases fills in size and status, a few at a time.
func (s *Server) inspectDatabases(parent context.Context, entries []databaseEntry, targets []dbinfo.Target) {
	inspect := s.InspectDB
	if inspect == nil {
		inspect = dbinfo.Inspect
	}
	ctx, cancel := context.WithTimeout(parent, databaseListTimeout)
	defer cancel()
	slots := make(chan struct{}, databaseParallel)
	var wg sync.WaitGroup
	for i := range targets {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break // the rest stay "unchecked"
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-slots }()
			res := inspect(ctx, targets[i])
			entries[i].Status = res.Status
			if res.Status == dbinfo.StatusOK && res.SizeBytes >= 0 {
				size := res.SizeBytes
				entries[i].SizeBytes = &size
			}
		}(i)
	}
	wg.Wait()
}
