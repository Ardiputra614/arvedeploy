package dbinfo

import (
	"context"
	"os"
	"testing"
)

// Runs against a real server when ARVEDEPLOY_TEST_POSTGRES_DSN is set (a URL
// with a password, over TCP).
func TestInspectPostgres(t *testing.T) {
	dsn := os.Getenv("ARVEDEPLOY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("ARVEDEPLOY_TEST_POSTGRES_DSN not set")
	}
	found := Detect(map[string]string{"DATABASE_URL": dsn})
	if len(found) != 1 || !checkable(found[0]) {
		t.Skip("the DSN has no plain TCP address with a password")
	}
	target := found[0]
	if got := Inspect(context.Background(), target); got.Status != StatusOK || got.SizeBytes <= 0 {
		t.Fatalf("size: %+v", got)
	}
	missing := target
	missing.Name = "arvedeploy_no_such_database"
	if got := Inspect(context.Background(), missing); got.Status != StatusMissing {
		t.Fatalf("missing database: %+v", got)
	}
	wrong := target
	wrong.Password += "x"
	if got := Inspect(context.Background(), wrong); got.Status != StatusAuth {
		t.Fatalf("wrong password: %+v", got)
	}
}

// Same against MariaDB when ARVEDEPLOY_TEST_MARIADB_DSN is set
// (user:password@tcp(127.0.0.1:3306)/database).
func TestInspectMariaDB(t *testing.T) {
	dsn := os.Getenv("ARVEDEPLOY_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("ARVEDEPLOY_TEST_MARIADB_DSN not set")
	}
	found := Detect(map[string]string{"DB_DSN": dsn})
	if len(found) != 1 || !checkable(found[0]) {
		t.Fatalf("cannot use the DSN: %+v", found)
	}
	target := found[0]
	if got := Inspect(context.Background(), target); got.Status != StatusOK || got.SizeBytes < 0 {
		t.Fatalf("size: %+v", got)
	}
	wrong := target
	wrong.Password += "x"
	if got := Inspect(context.Background(), wrong); got.Status != StatusAuth {
		t.Fatalf("wrong password: %+v", got)
	}
}
