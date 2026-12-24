package dbinfo

import (
	"context"
	"reflect"
	"testing"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want []Target
	}{
		{"nothing", map[string]string{"APP_KEY": "x"}, nil},
		{"postgres url", map[string]string{"DATABASE_URL": "postgres://u:p%40ss@127.0.0.1:5432/arv_a?sslmode=disable"},
			[]Target{{Engine: "postgres", Host: "127.0.0.1", Port: 5432, Name: "arv_a", User: "u", Password: "p@ss", TLS: "disable", Variables: []string{"DATABASE_URL"}}}},
		{"same database twice", map[string]string{
			"DB_CONNECTION": "postgres", "DB_DSN": "postgres://u:p@localhost/app", "DB_HOST": "127.0.0.1", "DB_DATABASE": "app", "DB_USERNAME": "u", "DB_PASSWORD": "p"},
			[]Target{{Engine: "postgres", Host: "localhost", Port: 5432, Name: "app", User: "u", Password: "p", Variables: []string{"DB_DSN", "DB_HOST", "DB_DATABASE", "DB_USERNAME", "DB_PASSWORD"}}}},
		{"wordpress host with port", map[string]string{"DB_HOST": "127.0.0.1:3307", "DB_NAME": "wp", "DB_USER": "w", "DB_PASSWORD": "p"},
			[]Target{{Engine: "mariadb", Host: "127.0.0.1", Port: 3307, Name: "wp", User: "w", Password: "p", Variables: []string{"DB_HOST", "DB_NAME", "DB_USER", "DB_PASSWORD"}}}},
		{"go mysql dsn", map[string]string{"DB_DSN": "u:p:w@tcp(db.example.com:3306)/shop?tls=true"},
			[]Target{{Engine: "mariadb", Host: "db.example.com", Port: 3306, Name: "shop", User: "u", Password: "p:w", TLS: "true", Variables: []string{"DB_DSN"}}}},
		{"libpq form", map[string]string{"DB_DSN": "host=h.neon.tech user=u password='a b' dbname=d sslmode=require"},
			[]Target{{Engine: "postgres", Host: "h.neon.tech", Port: 5432, Name: "d", User: "u", Password: "a b", TLS: "require", Variables: []string{"DB_DSN"}}}},
		{"sqlite", map[string]string{"DB_CONNECTION": "sqlite", "DB_DATABASE": "/data/db.sqlite"},
			[]Target{{Engine: "sqlite", Variables: []string{"DB_CONNECTION"}}}},
		{"not understood", map[string]string{"DATABASE_URL": "redis://localhost"},
			[]Target{{Variables: []string{"DATABASE_URL"}}}},
	}
	for _, c := range cases {
		if got := Detect(c.env); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %#v\nwant %#v", c.name, got, c.want)
		}
	}
}

func TestLocation(t *testing.T) {
	for host, local := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "10.0.0.2": false, "pg-x.aivencloud.com": false} {
		if (Target{Host: host}).Local() != local {
			t.Errorf("%s: local should be %v", host, local)
		}
	}
	if got := (Target{Host: "pg-x.aivencloud.com"}).Provider(); got != "Aiven" {
		t.Errorf("provider = %q", got)
	}
	if got := (Target{Host: "aivencloud.com.evil.example"}).Provider(); got != "" {
		t.Errorf("provider = %q", got)
	}
}

// A socket path, or a missing user or password, would let the driver sign in
// with the panel's own identity.
func TestInspectRefusesUnsafeTargets(t *testing.T) {
	ok := Target{Engine: EnginePostgres, Host: "127.0.0.1", Port: 5432, Name: "d", User: "u", Password: "p"}
	if !checkable(ok) {
		t.Fatal("a plain target must be checkable")
	}
	for name, change := range map[string]func(*Target){
		"socket":      func(x *Target) { x.Host = "/var/run/postgresql" },
		"two hosts":   func(x *Target) { x.Host = "a,b" },
		"no user":     func(x *Target) { x.User = "" },
		"no password": func(x *Target) { x.Password = "" },
		"no database": func(x *Target) { x.Name = "" },
		"bad port":    func(x *Target) { x.Port = 70000 },
		"sqlite":      func(x *Target) { x.Engine = EngineSQLite },
	} {
		x := ok
		change(&x)
		if got := Inspect(context.Background(), x); got.Status != StatusUnchecked || got.SizeBytes != -1 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The project's connection string must not choose which files are read.
func TestPostgresConfigIgnoresExtraParameters(t *testing.T) {
	target := Detect(map[string]string{"DATABASE_URL": "postgres://u:p@db.example.com/d?sslmode=require&sslkey=/etc/x&passfile=/etc/y"})[0]
	cfg, err := PostgresConfig(target)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "u" || cfg.Password != "p" || cfg.Database != "d" || cfg.Host != "db.example.com" || cfg.TLSConfig == nil || len(cfg.TLSConfig.Certificates) != 0 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}
