package serverbackup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/pgtool"
)

// testPrefix names the throwaway databases and roles of a restore test.
const testPrefix = "arvebackup_test_"

type restoreCase struct {
	label  string
	path   string
	client int
	counts map[string]int64 // nil: count what the dump holds
	// supabase: the public schema may lean on the extensions the service
	// keeps in a schema of their own.
	supabase bool
}

// Verify restores every PostgreSQL dump of an unpacked backup into a throwaway
// database on this server and compares the tables and rows that arrive with
// those that were backed up. It returns a short summary. The real databases
// are never connected to.
//
// The restore runs as a throwaway login role without any special rights, so
// that a hostile object in a dump cannot act as the superuser.
func Verify(ctx context.Context, dir string) (string, error) {
	cases, err := restoreCases(ctx, dir)
	if err != nil {
		return "", err
	}
	if len(cases) == 0 {
		return "", errors.New("cadangan tidak berisi database")
	}
	removeLeftovers(ctx)
	var failures []string
	var tables int
	var rows int64
	for _, c := range cases {
		n, r, err := restoreOne(ctx, c)
		if err != nil {
			failures = append(failures, c.label+": "+err.Error())
			continue
		}
		tables, rows = tables+n, rows+r
	}
	if len(failures) > 0 {
		return "", errors.New(strings.Join(failures, "; "))
	}
	return fmt.Sprintf("%d database, %d tabel, %d baris cocok", len(cases), tables, rows), nil
}

// restoreCases lists the dumps of a backup: the panel's own database, the
// arv_* databases backup.sh takes, and those named by the projects.
func restoreCases(ctx context.Context, dir string) ([]restoreCase, error) {
	major, err := serverMajor(ctx)
	if err != nil {
		return nil, err
	}
	local, ok := pgtool.Pick(major)
	if !ok {
		return nil, fmt.Errorf("pg_restore %d tidak ada", major)
	}
	var cases []restoreCase
	if paths, _ := filepath.Glob(filepath.Join(dir, "metadata.dump")); len(paths) == 1 {
		cases = append(cases, restoreCase{label: "arvedeploy", path: paths[0], client: local})
	}
	paths, err := filepath.Glob(filepath.Join(dir, "postgres_apps", "*.dump"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	for _, p := range paths {
		cases = append(cases, restoreCase{label: strings.TrimSuffix(filepath.Base(p), ".dump"), path: p, client: local})
	}
	m, err := LoadManifest(filepath.Join(dir, "databases", ManifestName))
	if err != nil {
		return nil, fmt.Errorf("cadangan tanpa daftar database project: %w", err)
	}
	for _, d := range m.Databases {
		if d.File == "" || d.File != filepath.Base(d.File) {
			continue
		}
		cases = append(cases, restoreCase{
			label: d.Projects, path: filepath.Join(dir, "databases", d.File), client: d.Client, counts: d.Counts,
			supabase: d.Where == "Supabase",
		})
	}
	return cases, nil
}

func serverMajor(ctx context.Context) (int, error) {
	out, err := AsPostgres(ctx, "SHOW server_version_num;\n")
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(out)
	return n / 10000, err
}

func restoreOne(ctx context.Context, c restoreCase) (tables int, rows int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	want := c.counts
	if want == nil {
		if want, err = pgtool.DataCounts(ctx, c.client, c.path); err != nil {
			return 0, 0, err
		}
	}
	toc, err := pgtool.Contents(ctx, c.client, c.path)
	if err != nil {
		return 0, 0, err
	}

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return 0, 0, err
	}
	name, password := testPrefix+hex.EncodeToString(raw[:6]), hex.EncodeToString(raw[6:])
	port, err := AsPostgres(ctx, "SHOW port;\n")
	if err != nil {
		return 0, 0, err
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		return 0, 0, err
	}
	defer drop(context.WithoutCancel(ctx), name)
	if _, err := AsPostgres(ctx, fmt.Sprintf(
		"CREATE ROLE %q LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '%s';\nCREATE DATABASE %q OWNER %q TEMPLATE template0 ENCODING 'UTF8';\n",
		name, password, name, name)); err != nil {
		return 0, 0, err
	}
	// The dump brings its own public schema when it was made of that schema
	// alone; otherwise it expects one to be there.
	sql := fmt.Sprintf("\\connect %s\nDROP SCHEMA public CASCADE;\n", name)
	if !strings.Contains(toc, " SCHEMA - public ") {
		sql += fmt.Sprintf("CREATE SCHEMA public AUTHORIZATION %q;\n", name)
	}
	if c.supabase {
		sql += fmt.Sprintf("CREATE SCHEMA extensions;\nCREATE EXTENSION \"uuid-ossp\" SCHEMA extensions;\n"+
			"CREATE EXTENSION pgcrypto SCHEMA extensions;\nGRANT USAGE ON SCHEMA extensions TO %q;\n", name)
	}
	if _, err := AsPostgres(ctx, sql); err != nil {
		return 0, 0, err
	}

	target := dbinfo.Target{Engine: dbinfo.EnginePostgres, Host: "127.0.0.1", Port: p, Name: name, User: name, Password: password, TLS: "disable"}
	skipped := pgtool.Load(ctx, c.client, target, c.path)
	got, err := pgtool.TableCounts(ctx, target)
	if err != nil {
		return 0, 0, err
	}
	var wrong []string
	for table, n := range want {
		if have, ok := got[table]; !ok {
			wrong = append(wrong, table+" tidak ada")
		} else if have != n {
			wrong = append(wrong, fmt.Sprintf("%s %d baris, seharusnya %d", table, have, n))
		}
		rows += n
	}
	if len(wrong) > 0 {
		sort.Strings(wrong)
		if len(wrong) > 3 {
			wrong = append(wrong[:3], fmt.Sprintf("dan %d lagi", len(wrong)-3))
		}
		msg := strings.Join(wrong, ", ")
		if skipped != "" {
			msg += " (" + skipped + ")"
		}
		return 0, 0, errors.New(msg)
	}
	return len(want), rows, nil
}

func drop(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, _ = AsPostgres(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %q WITH (FORCE);\nDROP ROLE IF EXISTS %q;\n", name, name))
}

// removeLeftovers drops what a test that was cut off left behind.
func removeLeftovers(ctx context.Context) {
	out, err := AsPostgres(ctx, "SELECT rolname FROM pg_roles WHERE rolname ~ '^"+testPrefix+"[0-9a-f]{12}$';\n")
	if err != nil {
		return
	}
	for _, name := range strings.Fields(out) {
		drop(ctx, name)
	}
}
