package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/drivebackup"
)

// driveCommand is the root-only half of "arvedeploy backup drive":
//
//	arvedeploy-api drive connect <config>          client ID and secret as JSON on stdin
//	arvedeploy-api drive upload <config> <file>    upload, then delete old backups
func driveCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 2*time.Hour)
	defer stop()
	client := drivebackup.New()
	switch {
	case len(args) == 2 && args[0] == "connect":
		var cfg drivebackup.Config
		if err := json.NewDecoder(io.LimitReader(stdin, 8<<10)).Decode(&cfg); err != nil || cfg.ClientID == "" || cfg.ClientSecret == "" {
			return errors.New("client_id and client_secret are required")
		}
		cfg.RefreshToken, cfg.FolderID = "", ""
		// The same folder is used again when the account is reconnected.
		if old, err := drivebackup.Load(args[1]); err == nil && old.ClientID == cfg.ClientID {
			cfg.FolderID = old.FolderID
		}
		err := client.Connect(ctx, &cfg, func(u, code string) {
			fmt.Fprintf(stdout, "\n  Di HP atau laptop, buka : %s\n  Masukkan kode           : %s\n\nMenunggu persetujuan...\n", u, code)
		})
		if err != nil {
			return err
		}
		return drivebackup.Save(args[1], &cfg)
	case len(args) == 3 && args[0] == "upload":
		cfg, err := drivebackup.Load(args[1])
		if err != nil {
			return errors.New("Google Drive is not connected (arvedeploy backup drive connect)")
		}
		size, err := client.Upload(ctx, cfg, args[2])
		// The folder may have been created just now.
		if saveErr := drivebackup.Save(args[1], cfg); err == nil {
			err = saveErr
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Uploaded to Google Drive: %d bytes\n", size)
		if n, err := client.Prune(ctx, cfg); err != nil {
			fmt.Fprintln(stdout, "Could not delete old backups:", err)
		} else if n > 0 {
			fmt.Fprintf(stdout, "Deleted %d backups older than 30 days\n", n)
		}
		return nil
	}
	return errors.New("usage: drive connect <config> | drive upload <config> <file>")
}
