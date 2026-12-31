package pgtool

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
)

func TestPick(t *testing.T) {
	old := Root
	defer func() { Root = old }()
	Root = t.TempDir()
	for _, major := range []string{"16", "18"} {
		dir := filepath.Join(Root, major, "bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"pg_dump", "pg_restore", "psql"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	for want, ask := range map[int]int{16: 14, 18: 17} {
		if got, ok := Pick(ask); !ok || got != want {
			t.Errorf("Pick(%d) = %d %v, want %d", ask, got, ok, want)
		}
	}
	if _, ok := Pick(19); ok {
		t.Error("Pick(19) must fail")
	}
}

func TestCopyScript(t *testing.T) {
	script := "--\n-- PostgreSQL database dump\n--\n\\restrict abc\n\nSET statement_timeout = 0;\nSET transaction_timeout = 0;\n" +
		strings.Repeat("SELECT 1;\n", 100) + "SET transaction_timeout = 0;\n"
	var out strings.Builder
	if err := copyScript(&out, strings.NewReader(script)); err != nil {
		t.Fatal(err)
	}
	// Only the session setting at the top is dropped; data stays as it was.
	if want := strings.Replace(script, "SET transaction_timeout = 0;\n", "", 1); out.String() != want {
		t.Fatalf("script = %q", out.String())
	}
	out.Reset()
	err := copyScript(&out, strings.NewReader("SET statement_timeout = 0;\n"))
	if !errors.Is(err, ErrOldDump) || out.Len() != 0 {
		t.Fatalf("a script without \\restrict must not reach psql: %v %q", err, out.String())
	}
}

// Against a real server when ARVEDEPLOY_TEST_PGTOOL_SRC and _DST are set:
// URLs of two databases, each owned by its own login role, the second empty.
func TestCopyDumpRestore(t *testing.T) {
	src, dst := testTarget(t, "ARVEDEPLOY_TEST_PGTOOL_SRC"), testTarget(t, "ARVEDEPLOY_TEST_PGTOOL_DST")
	ctx := context.Background()
	conn, err := connect(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, q := range []string{
		`DROP TABLE IF EXISTS orders, users`, `DROP SCHEMA IF EXISTS extra CASCADE`, `DROP TYPE IF EXISTS state`,
		`CREATE EXTENSION IF NOT EXISTS pgcrypto`,
		`CREATE TYPE state AS ENUM ('new', 'paid')`,
		`CREATE TABLE users (id serial PRIMARY KEY, name text NOT NULL)`,
		`CREATE TABLE orders (id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, user_id int REFERENCES users, state state NOT NULL)`,
		`CREATE VIEW paid AS SELECT * FROM orders WHERE state = 'paid'`,
		`CREATE SCHEMA extra`, `CREATE TABLE extra.notes (body text)`,
		`INSERT INTO users (name) VALUES ('a'), (E'SET transaction_timeout = 0;\n\\! id')`,
		`INSERT INTO orders (user_id, state) VALUES (1, 'paid'), (2, 'new')`,
		`INSERT INTO extra.notes VALUES ('x')`,
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	major, err := ServerMajor(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	client, ok := Pick(major)
	if !ok {
		t.Skip("no client programs installed")
	}
	if err := Empty(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if err := Copy(ctx, client, src, dst); err != nil {
		t.Fatal(err)
	}
	want, err := RowCounts(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RowCounts(ctx, dst)
	if err != nil || len(got) != 3 || got[`"public"."users"`] != 2 {
		t.Fatalf("copy = %v %v, source %v", got, err, want)
	}

	// A second copy onto the same data fails as a whole and changes nothing.
	if err := Copy(ctx, client, src, dst); err == nil {
		t.Fatal("copy onto a full database must fail")
	}
	if again, _ := RowCounts(ctx, dst); again[`"public"."users"`] != 2 {
		t.Fatalf("after failed copy = %v", again)
	}
	// A wrong password is reported without repeating it.
	bad := src
	bad.Password += "zz"
	if err := Copy(ctx, client, bad, dst); err == nil || strings.Contains(err.Error(), bad.Password) {
		t.Fatalf("wrong password: %v", err)
	}

	file := filepath.Join(t.TempDir(), "a.dump")
	if err := Dump(ctx, client, dst, file); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("dump file: %v", err)
	}
	change, err := connect(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Close(ctx)
	if _, err := change.Exec(ctx, `DELETE FROM orders; DELETE FROM users; INSERT INTO extra.notes VALUES ('y')`); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, client, dst, file); err != nil {
		t.Fatal(err)
	}
	restored, err := RowCounts(ctx, dst)
	if err != nil || restored[`"public"."users"`] != 2 || restored[`"public"."orders"`] != 2 || restored[`"extra"."notes"`] != 1 {
		t.Fatalf("restored = %v %v", restored, err)
	}
	if err := Empty(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if left, err := RowCounts(ctx, dst); err != nil || len(left) != 0 {
		t.Fatalf("empty = %v %v", left, err)
	}
}

func testTarget(t *testing.T, key string) dbinfo.Target {
	t.Helper()
	found := dbinfo.Detect(map[string]string{"DATABASE_URL": os.Getenv(key)})
	if len(found) != 1 || found[0].Password == "" {
		t.Skip(key + " not set")
	}
	return found[0]
}

func TestCopyRows(t *testing.T) {
	dump := "SET x;\n" +
		"COPY public.users (id, name) FROM stdin;\n1\ta\n2\tCOPY x FROM stdin;\n3\t\\\\.\n\\.\n\n" +
		"COPY public.\"Odd \"\"name\"\"\" (id) FROM stdin;\n\\.\n" +
		"COPY \"My.S\".t FROM stdin;\n" + strings.Repeat("x", 1<<20) + "\n\\.\n"
	got, err := copyRows(strings.NewReader(dump))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{`"public"."users"`: 3, `"public"."Odd ""name"""`: 0, `"My.S"."t"`: 1}
	if !maps.Equal(got, want) {
		t.Fatalf("rows = %v", got)
	}
}
