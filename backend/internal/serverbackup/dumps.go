package serverbackup

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/arvedeploy/arvedeploy/internal/pgtool"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// ManifestName is the list of dumps inside a backup's database folder.
const ManifestName = "manifest.json"

// Dumped is one database dump in a backup.
type Dumped struct {
	Database
	File   string           `json:"file,omitempty"`
	Client int              `json:"client,omitempty"` // major version of pg_dump
	Counts map[string]int64 `json:"counts,omitempty"` // rows per table at the dump's snapshot
}

// Manifest describes the databases dumped from the projects' variables.
type Manifest struct {
	Databases []Dumped `json:"databases"`
	Others    []string `json:"not_covered,omitempty"`
	Errors    []string `json:"errors,omitempty"`
}

// Failures sums up what could not be dumped, or "".
func (m *Manifest) Failures() string {
	out := slices.Clone(m.Errors)
	for _, d := range m.Databases {
		if d.Error != "" {
			out = append(out, fmt.Sprintf("database %s: %s", d.Projects, d.Error))
		}
	}
	return strings.Join(out, "; ")
}

// LoadManifest reads a manifest written by Dump.
func LoadManifest(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &m, nil
}

// EnvFile reads KEY=VALUE lines of the panel's environment file, in which a
// value may be quoted.
func EnvFile(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		out[key] = value
	}
	return out, nil
}

// Source is a database named by one or more projects.
type Source struct {
	Target   dbinfo.Target
	Projects []string
}

// coveredLocally reports whether backup.sh already dumps the database: it
// takes every arv_* database of this server's PostgreSQL.
func coveredLocally(t dbinfo.Target) bool {
	return t.Local() && strings.HasPrefix(t.Name, "arv_")
}

// Sources finds the PostgreSQL databases the projects' runtime variables name.
// A database used by several projects appears once.
func Sources(ctx context.Context, st store.Store, masterKey []byte) ([]Source, []string, error) {
	projects, err := st.ListProjects(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list projects: %w", err)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Name < projects[j].Name })
	var out []Source
	var problems []string
	seen := map[string]int{}
	for _, p := range projects {
		if !p.Preset.IsNative() {
			continue
		}
		vars, err := st.ListEnvVars(ctx, p.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("read the variables of %s: %w", p.Name, err)
		}
		env := map[string]string{}
		for _, v := range vars {
			if v.Scope != "runtime" {
				continue
			}
			plain, err := crypto.DecryptAESGCM(masterKey, v.Ciphertext)
			if err != nil {
				problems = append(problems, fmt.Sprintf("variabel %s project %s tidak bisa dibaca", v.Key, p.Name))
				continue
			}
			env[v.Key] = string(plain)
		}
		for _, t := range dbinfo.Detect(env) {
			if t.Engine != dbinfo.EnginePostgres {
				if t.Engine == dbinfo.EngineMariaDB && !t.Local() {
					problems = append(problems, fmt.Sprintf("database MariaDB luar project %s tidak tercadang", p.Name))
				}
				continue
			}
			key := strings.ToLower(t.Host) + "\x00" + strconv.Itoa(t.Port) + "\x00" + t.Name + "\x00" + t.User
			if i, ok := seen[key]; ok {
				if !slices.Contains(out[i].Projects, p.Name) {
					out[i].Projects = append(out[i].Projects, p.Name)
				}
				continue
			}
			seen[key] = len(out)
			out = append(out, Source{Target: t, Projects: []string{p.Name}})
		}
	}
	return out, problems, nil
}

var unsafeName = regexp.MustCompile(`[^a-z0-9]+`)

func where(t dbinfo.Target) string {
	switch {
	case t.Local():
		return "server ini"
	case t.Provider() != "":
		return t.Provider()
	}
	return t.Host
}

// Dump writes one dump per database that backup.sh does not already take, one
// at a time, and the manifest. A database that cannot be dumped is recorded
// and the others are still taken. In Supabase only the public schema is the
// application's; the rest belongs to the service.
func Dump(ctx context.Context, sources []Source, dir string, problems []string) (*Manifest, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m := &Manifest{Databases: []Dumped{}, Errors: problems}
	for i, s := range sources {
		t := s.Target
		if coveredLocally(t) {
			continue
		}
		d := Dumped{Database: Database{Name: t.Name, Projects: strings.Join(s.Projects, ", "), Where: where(t)}}
		err := func() error {
			if t.Host == "" || t.Name == "" || t.User == "" || t.Password == "" {
				return errors.New("alamat di Environment tidak lengkap")
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
			defer cancel()
			// Supabase's pooler gives pg_dump a session only on 5432, not on the
			// transaction port apps often use.
			if t.Port == 6543 && strings.HasSuffix(strings.ToLower(t.Host), ".pooler.supabase.com") {
				t.Port = 5432
			}
			major, err := pgtool.ServerMajor(ctx, t)
			if err != nil {
				return fmt.Errorf("tidak bisa dihubungi: %s", redact(err.Error(), t.Password))
			}
			client, ok := pgtool.Pick(major)
			if !ok {
				return fmt.Errorf("butuh PostgreSQL client %d (sudo arvedeploy toolchain install pgclient)", major)
			}
			schema := ""
			if t.Provider() == "Supabase" {
				schema = "public"
			}
			slug := strings.Trim(unsafeName.ReplaceAllString(strings.ToLower(s.Projects[0]+"-"+t.Name), "-"), "-")
			d.File, d.Client = fmt.Sprintf("%02d-%s.dump", i+1, slug), client
			path := filepath.Join(dir, d.File)
			if d.Counts, err = pgtool.DumpCounted(ctx, client, t, path, schema); err != nil {
				return errors.New(redact(err.Error(), t.Password))
			}
			counts := d.Counts
			if counts == nil {
				if counts, err = pgtool.DataCounts(ctx, client, path); err != nil {
					return err
				}
			}
			d.Tables = len(counts)
			for _, n := range counts {
				d.Rows += n
			}
			return nil
		}()
		if err != nil {
			d.Error, d.File = err.Error(), ""
		}
		m.Databases = append(m.Databases, d)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return m, os.WriteFile(filepath.Join(dir, ManifestName), raw, 0o600)
}

func redact(s, secret string) string {
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "***")
	}
	return s
}

// Uncovered lists the databases of this server's PostgreSQL that no backup
// takes: neither backup.sh (arvedeploy, arv_*) nor a project's variables.
func Uncovered(ctx context.Context, sources []Source) []string {
	list, err := AsPostgres(ctx, "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY 1;\n")
	if err != nil {
		return nil
	}
	named := map[string]bool{"postgres": true, "arvedeploy": true}
	for _, s := range sources {
		if s.Target.Local() {
			named[s.Target.Name] = true
		}
	}
	var out []string
	for _, name := range strings.Fields(list) {
		if !named[name] && !strings.HasPrefix(name, "arv_") && !strings.HasPrefix(name, testPrefix) {
			out = append(out, name)
		}
	}
	return out
}

// DumpProjects is Dump for the panel installed with the environment file at
// envPath.
func DumpProjects(ctx context.Context, envPath, dir string) (*Manifest, error) {
	env, err := EnvFile(envPath)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(env["ARVEDEPLOY_MASTER_KEY"])
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s has no usable ARVEDEPLOY_MASTER_KEY", envPath)
	}
	st, err := store.NewPostgresStore(ctx, env["ARVEDEPLOY_DB_DSN"])
	if err != nil {
		return nil, fmt.Errorf("open the panel's database: %w", err)
	}
	defer st.Close()
	sources, problems, err := Sources(ctx, st, key)
	if err != nil {
		return nil, err
	}
	m, err := Dump(ctx, sources, dir, problems)
	if err != nil {
		return nil, err
	}
	m.Others = Uncovered(ctx, sources)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return m, os.WriteFile(filepath.Join(dir, ManifestName), raw, 0o600)
}
