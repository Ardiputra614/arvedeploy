package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/serverbackup"
)

func TestBackupRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	now := time.Now().UTC()
	manifest := func(m serverbackup.Manifest) string {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "manifest.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	run := func(args ...string) *serverbackup.Status {
		t.Helper()
		if err := backupCommand(append([]string{"record", path}, args...), io.Discard); err != nil {
			t.Fatal(err)
		}
		s, err := serverbackup.LoadStatus(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	due := func() bool {
		err := backupCommand([]string{"due", path}, io.Discard)
		if err != nil && !errors.Is(err, errNotDue) {
			t.Fatal(err)
		}
		return err == nil
	}

	if s := run("enable"); !s.Enabled || s.EnabledAt.IsZero() {
		t.Fatalf("enable = %+v", s)
	}
	good := serverbackup.Database{Name: "a", Projects: "A", Where: "Aiven", Tables: 1, Rows: 2}
	s := run("ok", "one.enc", manifest(serverbackup.Manifest{Databases: []serverbackup.Dumped{{Database: good}}}))
	if s.LastError != "" || s.LastOKAt.Before(now) || len(s.Databases) != 1 || s.Archive != "one.enc" {
		t.Fatalf("ok = %+v", s)
	}
	last := s.LastOKAt

	// One database missing: not a good backup.
	bad := good
	bad.Projects, bad.Error = "B", "tidak bisa dihubungi"
	s = run("ok", "two.enc", manifest(serverbackup.Manifest{Databases: []serverbackup.Dumped{{Database: good}, {Database: bad}}}))
	if s.LastError != "database B: tidak bisa dihubungi" || !s.LastOKAt.Equal(last) {
		t.Fatalf("partial = %+v", s)
	}
	s = run("ok", "three.enc", filepath.Join(dir, "missing"))
	if s.LastError == "" || !s.LastOKAt.Equal(last) {
		t.Fatalf("no manifest = %+v", s)
	}
	if s = run("fail", "disk penuh"); s.LastError != "disk penuh" {
		t.Fatalf("fail = %+v", s)
	}
	if s = run("disable"); s.Enabled || len(s.Problems(now)) != 0 {
		t.Fatalf("disable = %+v", s)
	}

	if !due() {
		t.Error("a restore test is due when there was none")
	}
	s.Check = &serverbackup.Check{At: now.Add(-24 * time.Hour), OK: true}
	if err := serverbackup.SaveStatus(path, s, panelGroup); err != nil {
		t.Fatal(err)
	}
	if due() {
		t.Error("not due a day after a passed test")
	}
	s.Check.At = now.Add(-7 * 24 * time.Hour)
	if err := serverbackup.SaveStatus(path, s, panelGroup); err != nil {
		t.Fatal(err)
	}
	if !due() {
		t.Error("due after a week")
	}
}
