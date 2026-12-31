// Package serverbackup is the part of the daily server backup that needs to
// understand the projects: dumping the databases their variables point at,
// proving a backup can be restored, and reporting how the last run went.
package serverbackup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// StaleAfter is how old the last good backup may get before it is reported:
// one day plus the timer's delay and the time a run takes.
const StaleAfter = 26 * time.Hour

// Database is one database in a backup.
type Database struct {
	Name     string `json:"name"`
	Projects string `json:"projects"`
	Where    string `json:"where"` // "server ini", a provider or a host
	Tables   int    `json:"tables"`
	Rows     int64  `json:"rows"`
	Error    string `json:"error,omitempty"`
}

// Check is the outcome of the last restore test.
type Check struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Message string    `json:"message"`
}

// Status is what the last runs left behind. It holds no secrets.
type Status struct {
	Enabled   bool       `json:"enabled"`
	EnabledAt time.Time  `json:"enabled_at"`
	LastRunAt time.Time  `json:"last_run_at"`
	LastOKAt  time.Time  `json:"last_ok_at"`
	LastError string     `json:"last_error,omitempty"`
	Archive   string     `json:"archive,omitempty"`
	Databases []Database `json:"databases,omitempty"`
	Others    []string   `json:"not_covered,omitempty"` // local databases no backup takes
	Check     *Check     `json:"restore_test,omitempty"`
}

// LoadStatus returns an empty status when there is none yet.
func LoadStatus(path string) (*Status, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Status{}, nil
	}
	if err != nil {
		return nil, err
	}
	var s Status
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

// SaveStatus writes the status readable by the panel's group (the API shows
// it) and nobody else.
func SaveStatus(path string, s *Status, group string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".backup-status-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Chmod(0o640)
	}
	if g, gerr := user.LookupGroup(group); err == nil && gerr == nil {
		if gid, cerr := strconv.Atoi(g.Gid); cerr == nil {
			_ = tmp.Chown(-1, gid) // only root may; others keep their own group
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Problem is something the owner should know about.
type Problem struct {
	ID      string
	Title   string
	Message string
	At      time.Time
}

// Problems lists what is wrong now. Nothing is wrong while the daily backup
// was never set up or has been switched off.
func (s *Status) Problems(now time.Time) []Problem {
	if !s.Enabled {
		return nil
	}
	var out []Problem
	switch since := s.LastOKAt; {
	case s.LastError != "":
		out = append(out, Problem{"backup-failed", "Cadangan harian gagal", s.LastError, s.LastRunAt})
	case since.IsZero() && now.Sub(s.EnabledAt) > StaleAfter:
		out = append(out, Problem{"backup-stale", "Cadangan harian belum pernah berhasil",
			"Jalankan: sudo arvedeploy backup now", s.EnabledAt})
	case !since.IsZero() && now.Sub(since) > StaleAfter:
		out = append(out, Problem{"backup-stale", "Cadangan harian sudah lama tidak berjalan",
			fmt.Sprintf("Cadangan terakhir yang berhasil %d jam lalu. Jalankan: sudo arvedeploy backup now", int(now.Sub(since).Hours())), since})
	}
	if s.Check != nil && !s.Check.OK {
		out = append(out, Problem{"backup-restore-test", "Uji pulih cadangan gagal", s.Check.Message, s.Check.At})
	}
	return out
}

var jakarta = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Jakarta"); err == nil {
		return loc
	}
	return time.FixedZone("WIB", 7*3600)
}()

func when(t time.Time) string {
	if t.IsZero() {
		return "belum pernah"
	}
	return t.In(jakarta).Format("2006-01-02 15:04 MST")
}

// Print writes the status for a person, short enough for a phone.
func (s *Status) Print(w io.Writer, now time.Time) {
	if !s.Enabled {
		fmt.Fprintln(w, "Cadangan harian belum dipasang: sudo arvedeploy backup setup")
		return
	}
	problems := s.Problems(now)
	if len(problems) == 0 {
		fmt.Fprintln(w, "AMAN")
	}
	for _, p := range problems {
		fmt.Fprintf(w, "PERHATIAN: %s. %s\n", p.Title, strings.TrimSpace(p.Message))
	}
	fmt.Fprintf(w, "Terakhir berhasil : %s\n", when(s.LastOKAt))
	switch {
	case s.Check == nil:
		fmt.Fprintln(w, "Uji pulih         : belum pernah (sudo arvedeploy backup verify)")
	case s.Check.OK:
		fmt.Fprintf(w, "Uji pulih         : lulus %s (%s)\n", when(s.Check.At), s.Check.Message)
	default:
		fmt.Fprintf(w, "Uji pulih         : GAGAL %s\n", when(s.Check.At))
	}
	if len(s.Databases) > 0 {
		fmt.Fprintln(w, "Database dari project:")
		for _, d := range s.Databases {
			state := fmt.Sprintf("%d tabel, %d baris", d.Tables, d.Rows)
			if d.Error != "" {
				state = "GAGAL: " + d.Error
			}
			fmt.Fprintf(w, "  %s (%s, %s): %s\n", d.Projects, d.Name, d.Where, state)
		}
	}
	fmt.Fprintln(w, "Ikut juga         : database arvedeploy dan arv_* di server, Environment, upload, SQLite")
	others := "gambar di R2/Cloudinary, ARVE Agent, ArveGuard, pengaturan Nginx/Cloudflared"
	if len(s.Others) > 0 {
		others += ", database lokal " + strings.Join(s.Others, ", ")
	}
	fmt.Fprintf(w, "Tidak ikut        : %s\n", others)
}
