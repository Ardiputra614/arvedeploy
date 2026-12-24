// Package pgtool copies, backs up and restores PostgreSQL databases with the
// server's client programs (pg_dump, pg_restore, psql). Connections are built
// from the separate fields of a dbinfo.Target; passwords travel in the child's
// environment, never in its arguments.
package pgtool

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/jackc/pgx/v5"
)

// Root holds the installed client versions, one directory per major version
// (Debian and Ubuntu layout). Tests point it elsewhere.
var Root = "/usr/lib/postgresql"

// Installed returns the major versions whose client programs are present,
// ascending.
func Installed() []int {
	entries, err := os.ReadDir(Root)
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range entries {
		major, err := strconv.Atoi(e.Name())
		if err != nil || !hasClients(major) {
			continue
		}
		out = append(out, major)
	}
	sort.Ints(out)
	return out
}

func hasClients(major int) bool {
	for _, name := range []string{"pg_dump", "pg_restore", "psql"} {
		if _, err := os.Stat(filepath.Join(binDir(major), name)); err != nil {
			return false
		}
	}
	return true
}

func binDir(major int) string { return filepath.Join(Root, strconv.Itoa(major), "bin") }

// Pick returns the oldest installed client that is at least major. pg_dump
// cannot read a server newer than itself, and a restore matches its server
// best with the same version.
func Pick(major int) (int, bool) {
	for _, m := range Installed() {
		if m >= major {
			return m, true
		}
	}
	return 0, false
}

// environ is the whole environment of a client program: nothing of the
// panel's own environment (its secrets, its database) is passed on.
func environ(t dbinfo.Target) []string {
	mode := strings.ToLower(t.TLS)
	switch mode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		mode = "prefer"
	}
	return []string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"PGHOST=" + t.Host,
		"PGPORT=" + strconv.Itoa(t.Port),
		"PGUSER=" + t.User,
		"PGPASSWORD=" + t.Password,
		"PGDATABASE=" + t.Name,
		"PGSSLMODE=" + mode,
		"PGPASSFILE=/dev/null",
		"PGCONNECT_TIMEOUT=10",
		"PGCLIENTENCODING=UTF8",
	}
}

func command(ctx context.Context, major int, t dbinfo.Target, name string, args ...string) (*exec.Cmd, *tail) {
	cmd := exec.CommandContext(ctx, filepath.Join(binDir(major), name), args...)
	cmd.Env = environ(t)
	cmd.Dir = "/"
	errOut := &tail{}
	cmd.Stderr = errOut
	return cmd, errOut
}

// tail keeps the end of a program's error output.
type tail struct{ buf []byte }

func (t *tail) Write(p []byte) (int, error) {
	const max = 1000
	t.buf = append(t.buf, p...)
	if len(t.buf) > max {
		t.buf = t.buf[len(t.buf)-max:]
	}
	return len(p), nil
}

// failure builds an error from a program's output, without the passwords.
func failure(name string, err error, out *tail, secrets ...string) error {
	msg := strings.TrimSpace(strings.ToValidUTF8(string(out.buf), ""))
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "***")
		}
	}
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("%s: %s", name, msg)
}

// Dump writes a compressed (custom format) dump of src to path, readable only
// by the panel. A failed dump leaves no file behind.
func Dump(ctx context.Context, major int, src dbinfo.Target, path string) error {
	partial := path + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(partial)
	cmd, errOut := command(ctx, major, src, "pg_dump", "--format=custom", "--no-owner", "--no-acl", "--no-password")
	cmd.Stdout = f
	runErr := cmd.Run()
	if err := f.Close(); err != nil && runErr == nil {
		return err
	}
	if runErr != nil {
		return failure("pg_dump", runErr, errOut, src.Password)
	}
	return os.Rename(partial, path)
}

// Restore puts a dump made by Dump back into dst, replacing the objects the
// dump contains. It runs in one transaction: on any error dst is unchanged.
func Restore(ctx context.Context, major int, dst dbinfo.Target, path string) error {
	cmd, errOut := command(ctx, major, dst, "pg_restore", "--clean", "--if-exists", "--no-owner", "--no-acl",
		"--no-comments", "--single-transaction", "--exit-on-error", "--no-password", "--dbname="+dst.Name, path)
	if err := cmd.Run(); err != nil {
		return failure("pg_restore", err, errOut, dst.Password)
	}
	return nil
}

// headerLines is how far into a plain dump the session settings reach.
const headerLines = 60

// ErrOldDump means pg_dump does not protect its script with \restrict, so
// psql must not run it (CVE-2025-8714). A server update brings a newer one.
var ErrOldDump = errors.New("PostgreSQL client terlalu lama untuk menyalin dengan aman; perbarui paket server (apt upgrade), lalu coba lagi")

// copyScript passes a plain dump on to psql. It drops the one setting that
// older servers do not know (transaction_timeout, new in PostgreSQL 17) and
// refuses a script without \restrict.
func copyScript(dst io.Writer, src io.Reader) error {
	r := bufio.NewReaderSize(src, 64<<10)
	var head bytes.Buffer
	restricted := false
	for i := 0; i < headerLines; i++ {
		line, err := r.ReadString('\n')
		switch {
		case strings.HasPrefix(line, `\restrict `):
			restricted = true
			head.WriteString(line)
		case strings.TrimRight(line, "\r\n") == "SET transaction_timeout = 0;":
		default:
			head.WriteString(line)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if !restricted {
		return ErrOldDump
	}
	if _, err := dst.Write(head.Bytes()); err != nil {
		return err
	}
	_, err := io.Copy(dst, r)
	return err
}

// Copy loads all of src into the empty database dst in one transaction. src
// is only read. psql commits only after pg_dump finished successfully.
func Copy(ctx context.Context, major int, src, dst dbinfo.Target) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	dump, dumpErr := command(ctx, major, src, "pg_dump", "--format=plain", "--no-owner", "--no-acl", "--no-comments", "--no-password")
	load, loadErr := command(ctx, major, dst, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "--no-password", "-f", "-")
	// psql's result rows (from set_config and setval) are of no use.
	load.Stdout = io.Discard

	out, err := dump.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := load.StdinPipe()
	if err != nil {
		return err
	}
	if err := load.Start(); err != nil {
		return err
	}
	// Stop psql before closing its input on any failure, so that it can never
	// commit half a script.
	abort := func() {
		_ = load.Process.Kill()
		_ = load.Wait()
	}
	if err := dump.Start(); err != nil {
		abort()
		return err
	}
	copyErr := copyScript(in, out)
	if copyErr != nil {
		// psql ending early shows up as a write error: report its message.
		if errors.Is(copyErr, ErrOldDump) {
			abort()
			cancel()
			_ = dump.Wait()
			return copyErr
		}
		_, _ = io.Copy(io.Discard, out)
	}
	if err := dump.Wait(); err != nil {
		abort()
		return failure("pg_dump", err, dumpErr, src.Password)
	}
	if copyErr != nil {
		_ = in.Close()
		if err := load.Wait(); err != nil {
			return failure("psql", err, loadErr, src.Password, dst.Password)
		}
		return fmt.Errorf("copy database: %w", copyErr)
	}
	if err := in.Close(); err != nil {
		abort()
		return err
	}
	if err := load.Wait(); err != nil {
		return failure("psql", err, loadErr, src.Password, dst.Password)
	}
	return nil
}

func connect(ctx context.Context, t dbinfo.Target) (*pgx.Conn, error) {
	cfg, err := dbinfo.PostgresConfig(t)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

// ServerMajor asks the server for its major version.
func ServerMajor(ctx context.Context, t dbinfo.Target) (int, error) {
	conn, err := connect(ctx, t)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var num string
	if err := conn.QueryRow(ctx, "SHOW server_version_num").Scan(&num); err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(num)
	if err != nil {
		return 0, fmt.Errorf("unknown server version %q", num)
	}
	return n / 10000, nil
}

// RowCounts counts the rows of every table of the database, leaving out the
// system's tables and those that belong to an extension.
func RowCounts(ctx context.Context, t dbinfo.Target) (map[string]int64, error) {
	conn, err := connect(ctx, t)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := conn.Query(ctx, `SELECT n.nspname, c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p')
		  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
		  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`)
	if err != nil {
		return nil, err
	}
	var tables []pgx.Identifier
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, pgx.Identifier{schema, name})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, table := range tables {
		var n int64
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+table.Sanitize()).Scan(&n); err != nil {
			return nil, fmt.Errorf("count %s: %w", table.Sanitize(), err)
		}
		out[table.Sanitize()] = n
	}
	return out, nil
}

// Empty drops every schema the connecting user owns and recreates an empty
// public schema. Only for a database that holds nothing worth keeping.
func Empty(ctx context.Context, t dbinfo.Target) error {
	conn, err := connect(ctx, t)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, `SELECT nspname FROM pg_namespace
		WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema' AND pg_get_userbyid(nspowner) = current_user`)
	if err != nil {
		return err
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range schemas {
		if _, err := tx.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{name}.Sanitize()+" CASCADE"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS public"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
