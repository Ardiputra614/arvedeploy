package serverbackup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/pgtool"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// Runs against the PostgreSQL of a disposable machine, as root:
// ARVEDEPLOY_TEST_BACKUP=1 go test ./internal/serverbackup
func TestDumpAndVerify(t *testing.T) {
	if os.Getenv("ARVEDEPLOY_TEST_BACKUP") == "" || os.Geteuid() != 0 {
		t.Skip("ARVEDEPLOY_TEST_BACKUP not set (needs root and a disposable PostgreSQL)")
	}
	ctx := context.Background()
	sql := func(q string) string {
		t.Helper()
		out, err := AsPostgres(ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return out
	}
	const password = "s3cretbackuptest"
	cleanup := func() {
		_, _ = AsPostgres(ctx, "DROP DATABASE IF EXISTS shopbt WITH (FORCE);\nDROP DATABASE IF EXISTS forgottenbt WITH (FORCE);\nDROP ROLE IF EXISTS shopbt;\n")
	}
	cleanup()
	t.Cleanup(cleanup)
	sql("CREATE ROLE shopbt LOGIN PASSWORD '" + password + "';\nCREATE DATABASE shopbt OWNER shopbt;\nCREATE DATABASE forgottenbt;\n")
	sql(`\connect shopbt
CREATE SCHEMA extensions;
CREATE EXTENSION "uuid-ossp" SCHEMA extensions;
GRANT USAGE ON SCHEMA extensions TO shopbt;
SET ROLE shopbt;
CREATE TABLE users (id serial PRIMARY KEY, uid uuid NOT NULL DEFAULT extensions.uuid_generate_v4(), name text);
CREATE TABLE "Orders" (id serial PRIMARY KEY, user_id int REFERENCES users);
CREATE TABLE empty_one (id int);
CREATE VIEW names AS SELECT name FROM users;
INSERT INTO users (name) VALUES ('a'), (E'b\nc\\.d'), (NULL);
INSERT INTO "Orders" (user_id) VALUES (1), (2);
`)

	key := make([]byte, 32)
	st := store.NewMemoryStore()
	add := func(name, url string) {
		t.Helper()
		p := &models.Project{ID: "proj_" + name, Name: name, Slug: name, Preset: models.PresetGoBinary}
		if err := st.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		c, err := crypto.EncryptAESGCM(key, []byte(url))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertEnvVar(ctx, &models.EnvVar{ID: "env_" + name, ProjectID: p.ID, Key: "DATABASE_URL", Scope: "runtime", Ciphertext: c}); err != nil {
			t.Fatal(err)
		}
	}
	good := "postgres://shopbt:" + password + "@127.0.0.1:5432/shopbt?sslmode=disable"
	add("shop", good)
	add("shop-worker", good)
	add("broken", "postgres://shopbt:wrong"+password+"@127.0.0.1:5432/nothing?sslmode=disable")

	sources, problems, err := Sources(ctx, st, key)
	if err != nil || len(problems) != 0 || len(sources) != 2 {
		t.Fatalf("sources = %v %v %v", sources, problems, err)
	}
	if other := Uncovered(ctx, sources); !strings.Contains(strings.Join(other, " "), "forgottenbt") ||
		strings.Contains(strings.Join(other, " "), "shopbt") {
		t.Errorf("uncovered = %v", other)
	}

	dir := t.TempDir()
	m, err := Dump(ctx, sources, filepath.Join(dir, "databases"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Databases) != 2 {
		t.Fatalf("dumped = %+v", m.Databases)
	}
	broken, shop := m.Databases[0], m.Databases[1]
	if broken.Error == "" || broken.File != "" || strings.Contains(m.Failures(), password) {
		t.Errorf("broken = %+v", broken)
	}
	if shop.Error != "" || shop.Projects != "shop, shop-worker" || shop.Tables != 3 || shop.Rows != 5 {
		t.Fatalf("shop = %+v", shop)
	}

	// The two kinds of dump backup.sh makes itself.
	pgDump := func(path string, args ...string) {
		t.Helper()
		out, err := exec.Command("runuser", append([]string{"-u", "postgres", "--", "pg_dump", "-Fc"}, args...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pgDump(filepath.Join(dir, "metadata.dump"), "shopbt")
	pgDump(filepath.Join(dir, "postgres_apps", "arv_shop.dump"), "--create", "shopbt")

	summary, err := Verify(ctx, dir)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if summary != "3 database, 9 tabel, 15 baris cocok" {
		t.Errorf("summary = %q", summary)
	}

	// As in Supabase: only the public schema, which leans on an extension the
	// service keeps in a schema of its own.
	sources, _, _ = Sources(ctx, st, key)
	client, ok := pgtool.Pick(16)
	if !ok {
		t.Fatal("no client")
	}
	public := filepath.Join(t.TempDir(), "public.dump")
	counts, err := pgtool.DumpCounted(ctx, client, sources[1].Target, public, "public")
	if err != nil {
		t.Fatal(err)
	}
	n, rows, err := restoreOne(ctx, restoreCase{path: public, client: client, counts: counts, supabase: true})
	if err != nil || n != 3 || rows != 5 {
		t.Fatalf("supabase restore = %d %d %v", n, rows, err)
	}

	// A backup that does not give back what it should is reported.
	counts[`"public"."users"`] = 4
	counts[`"public"."gone"`] = 1
	if _, _, err := restoreOne(ctx, restoreCase{path: public, client: client, counts: counts, supabase: true}); err == nil ||
		!strings.Contains(err.Error(), "users") || !strings.Contains(err.Error(), "gone") {
		t.Errorf("wrong counts: %v", err)
	}
	if err := os.WriteFile(public, []byte("not a dump"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restoreOne(ctx, restoreCase{path: public, client: client}); err == nil {
		t.Error("a damaged dump must fail")
	}

	left := sql("SELECT (SELECT count(*) FROM pg_database WHERE datname LIKE 'arvebackup%') + (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'arvebackup%');\n")
	if left != "0" {
		t.Errorf("throwaway databases left: %s", left)
	}
	if got := sql("\\connect shopbt\nSELECT count(*) FROM users;\n"); got != "3" {
		t.Errorf("the source changed: %s", got)
	}
}
