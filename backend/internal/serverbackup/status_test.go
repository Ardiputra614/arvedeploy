package serverbackup

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProblems(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	ids := func(s Status) string {
		var out []string
		for _, p := range s.Problems(now) {
			out = append(out, p.ID)
		}
		return strings.Join(out, ",")
	}
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	for _, c := range []struct {
		name string
		s    Status
		want string
	}{
		{"never set up", Status{}, ""},
		{"switched off", Status{LastError: "x"}, ""},
		{"just set up", Status{Enabled: true, EnabledAt: ago(1)}, ""},
		{"never worked", Status{Enabled: true, EnabledAt: ago(27)}, "backup-stale"},
		{"fresh", Status{Enabled: true, EnabledAt: ago(900), LastOKAt: ago(25)}, ""},
		{"stale", Status{Enabled: true, EnabledAt: ago(900), LastOKAt: ago(27)}, "backup-stale"},
		{"failed", Status{Enabled: true, LastOKAt: ago(1), LastError: "x"}, "backup-failed"},
		{"test failed", Status{Enabled: true, LastOKAt: ago(1), Check: &Check{At: ago(1), Message: "x"}}, "backup-restore-test"},
	} {
		if got := ids(c.s); got != c.want {
			t.Errorf("%s: problems %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSaveLoadPrint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	if s, err := LoadStatus(path); err != nil || s.Enabled {
		t.Fatalf("no file = %+v %v", s, err)
	}
	now := time.Date(2026, 1, 10, 3, 0, 0, 0, time.UTC)
	in := &Status{Enabled: true, EnabledAt: now, LastOKAt: now, Others: []string{"lama"},
		Databases: []Database{{Name: "postgres", Projects: "ARVEPoS", Where: "Supabase", Tables: 3, Rows: 7}},
		Check:     &Check{At: now, OK: true, Message: "1 database, 3 tabel, 7 baris cocok"}}
	if err := SaveStatus(path, in, "no-such-group"); err != nil {
		t.Fatal(err)
	}
	s, err := LoadStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	s.Print(&out, now.Add(time.Hour))
	for _, want := range []string{"AMAN\n", "2026-01-10 10:00 WIB", "ARVEPoS (postgres, Supabase): 3 tabel, 7 baris", "database lokal lama"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}
