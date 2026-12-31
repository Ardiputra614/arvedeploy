package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/serverbackup"
)

// panelGroup may read the backup status, so the dashboard can warn.
const panelGroup = "arvedeploy"

// restoreTestEvery is how old the last passed restore test may get.
const restoreTestEvery = 7*24*time.Hour - 12*time.Hour

var errNotDue = errors.New("")

// backupCommand is the root-only half of "arvedeploy backup":
//
//	backup dumps  <envfile> <dir>                 dump the projects' databases
//	backup verify <unpacked backup> <status>      restore test
//	backup record <status> <event> [detail] [manifest]
//	backup due    <status>                        exit 0 when a restore test is due
//	backup status <status>                        print for a person
func backupCommand(args []string, stdout io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 3*time.Hour)
	defer stop()
	now := time.Now().UTC()
	switch {
	case len(args) == 3 && args[0] == "dumps":
		m, err := serverbackup.DumpProjects(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		for _, d := range m.Databases {
			if d.Error != "" {
				fmt.Fprintf(stdout, "  GAGAL %s (%s, %s): %s\n", d.Projects, d.Name, d.Where, d.Error)
				continue
			}
			fmt.Fprintf(stdout, "  %s (%s, %s): %d tabel, %d baris\n", d.Projects, d.Name, d.Where, d.Tables, d.Rows)
		}
		for _, e := range m.Errors {
			fmt.Fprintln(stdout, "  GAGAL:", e)
		}
		return nil
	case len(args) == 2 && args[0] == "status":
		st, err := serverbackup.LoadStatus(args[1])
		if err != nil {
			return err
		}
		st.Print(stdout, now)
		return nil
	case len(args) == 2 && args[0] == "due":
		st, err := serverbackup.LoadStatus(args[1])
		if err != nil {
			return err
		}
		if st.Check != nil && st.Check.OK && now.Sub(st.Check.At) < restoreTestEvery {
			return errNotDue
		}
		return nil
	case len(args) == 3 && args[0] == "verify":
		summary, verr := serverbackup.Verify(ctx, args[1])
		st, err := serverbackup.LoadStatus(args[2])
		if err != nil {
			return err
		}
		st.Check = &serverbackup.Check{At: now, OK: verr == nil, Message: summary}
		if verr != nil {
			st.Check.Message = verr.Error()
		}
		if err := serverbackup.SaveStatus(args[2], st, panelGroup); err != nil {
			return err
		}
		if verr != nil {
			return fmt.Errorf("uji pulih gagal: %w", verr)
		}
		fmt.Fprintln(stdout, "Uji pulih lulus:", summary)
		return nil
	case len(args) >= 3 && args[0] == "record":
		return record(args[1], args[2], args[3:], now)
	}
	return errors.New("usage: backup dumps|verify|record|due|status")
}

// record notes how a run ended. Events: enable, disable, ok <archive>
// <manifest>, fail <reason>.
func record(path, event string, args []string, now time.Time) error {
	st, err := serverbackup.LoadStatus(path)
	if err != nil {
		st = &serverbackup.Status{Enabled: true, EnabledAt: now}
	}
	switch {
	case event == "enable" && len(args) == 0:
		if !st.Enabled {
			st.Enabled, st.EnabledAt, st.LastError = true, now, ""
		}
	case event == "disable" && len(args) == 0:
		st.Enabled = false
	case event == "fail" && len(args) == 1:
		st.LastRunAt, st.LastError = now, args[0]
	case event == "ok" && len(args) == 2:
		st.LastRunAt, st.Archive, st.LastError = now, args[0], ""
		m, err := serverbackup.LoadManifest(args[1])
		if err != nil {
			st.LastError = "database project tidak ikut tercadang (lihat: arvedeploy logs backup)"
			st.Databases, st.Others = nil, nil
			break
		}
		st.Databases, st.Others = nil, m.Others
		for _, d := range m.Databases {
			st.Databases = append(st.Databases, d.Database)
		}
		// A backup that misses a database is not a good backup.
		if st.LastError = m.Failures(); st.LastError == "" {
			st.LastOKAt = now
		}
	default:
		return errors.New("usage: backup record <status> enable|disable|ok <archive> <manifest>|fail <reason>")
	}
	return serverbackup.SaveStatus(path, st, panelGroup)
}
