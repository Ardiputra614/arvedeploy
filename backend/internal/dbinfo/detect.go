// Package dbinfo finds the databases a project points at from its runtime
// environment variables, and reads their size and status with the project's
// own credentials. It only reads.
package dbinfo

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	EnginePostgres = "postgres"
	EngineMariaDB  = "mariadb"
	EngineSQLite   = "sqlite"
)

// Target is one database a project's variables point at. Password never
// leaves the server: it is not serialised.
type Target struct {
	Engine   string // "" when the address could not be understood
	Host     string
	Port     int
	Name     string
	User     string
	Password string `json:"-"`
	// TLS is the libpq sslmode for PostgreSQL, or the go-sql-driver tls
	// setting for MariaDB. Empty means the default for the location.
	TLS       string
	Variables []string // the variables this database was read from
}

// Local reports whether the database runs on this server.
func (t Target) Local() bool {
	h := strings.ToLower(t.Host)
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// Provider names a well known hosted database service, or "".
func (t Target) Provider() string {
	h := strings.ToLower(strings.TrimSuffix(t.Host, "."))
	for suffix, name := range map[string]string{
		".aivencloud.com":    "Aiven",
		".neon.tech":         "Neon",
		".supabase.co":       "Supabase",
		".supabase.com":      "Supabase",
		".rds.amazonaws.com": "Amazon RDS",
	} {
		if strings.HasSuffix(h, suffix) {
			return name
		}
	}
	return ""
}

// urlVariables hold a whole connection string.
var urlVariables = []string{"DATABASE_URL", "DB_DSN", "DB_URL"}

// Detect returns the databases named by a project's runtime variables. The
// same database named twice (DB_DSN and DB_*, say) is returned once.
func Detect(env map[string]string) []Target {
	var out []Target
	add := func(t Target) {
		for i := range out {
			o := &out[i]
			if o.Engine == t.Engine && sameHost(*o, t) && o.Port == t.Port && o.Name == t.Name && o.User == t.User {
				for _, v := range t.Variables {
					if !slices.Contains(o.Variables, v) {
						o.Variables = append(o.Variables, v)
					}
				}
				return
			}
		}
		out = append(out, t)
	}

	connection := engineName(env["DB_CONNECTION"])
	for _, key := range urlVariables {
		raw := strings.TrimSpace(env[key])
		if raw == "" {
			continue
		}
		t := parseDSN(raw, connection)
		t.Variables = []string{key}
		add(t)
	}

	if connection == EngineSQLite {
		add(Target{Engine: EngineSQLite, Variables: []string{"DB_CONNECTION"}})
		return out
	}
	name, nameKey := first(env, "DB_DATABASE", "DB_NAME")
	host := strings.TrimSpace(env["DB_HOST"])
	if host == "" || name == "" {
		return out
	}
	user, userKey := first(env, "DB_USERNAME", "DB_USER")
	password, passwordKey := first(env, "DB_PASSWORD", "DB_PASS")
	port, _ := strconv.Atoi(strings.TrimSpace(env["DB_PORT"]))
	// WordPress writes the port as "host:port".
	if h, p, err := net.SplitHostPort(host); err == nil {
		host = h
		if n, err := strconv.Atoi(p); err == nil && port == 0 {
			port = n
		}
	}
	engine := connection
	if engine == "" {
		if port == 5432 {
			engine = EnginePostgres
		} else {
			engine = EngineMariaDB
		}
	}
	if port == 0 {
		port = defaultPort(engine)
	}
	t := Target{Engine: engine, Host: host, Port: port, Name: name, User: user, Password: password}
	for _, k := range []string{"DB_HOST", nameKey, userKey, passwordKey} {
		if k != "" {
			t.Variables = append(t.Variables, k)
		}
	}
	add(t)
	return out
}

func sameHost(a, b Target) bool {
	if a.Local() && b.Local() {
		return true
	}
	return strings.EqualFold(a.Host, b.Host)
}

func first(env map[string]string, keys ...string) (value, key string) {
	for _, k := range keys {
		if env[k] != "" {
			return env[k], k
		}
	}
	return "", ""
}

func engineName(connection string) string {
	switch strings.ToLower(strings.TrimSpace(connection)) {
	case "mysql", "mariadb":
		return EngineMariaDB
	case "pgsql", "postgres", "postgresql", "pgx":
		return EnginePostgres
	case "sqlite", "sqlite3":
		return EngineSQLite
	}
	return ""
}

func defaultPort(engine string) int {
	if engine == EnginePostgres {
		return 5432
	}
	return 3306
}

// goMySQL matches go-sql-driver DSNs: user:password@tcp(host:port)/name?params
var goMySQL = regexp.MustCompile(`^([^:@/]*)(?::(.*))?@tcp\(([^)]*)\)/([^?]*)(?:\?(.*))?$`)

// parseDSN reads a connection string. connection is DB_CONNECTION's engine,
// used when the string does not say which server it is for.
func parseDSN(raw, connection string) Target {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "sqlite:") || strings.HasPrefix(lower, "file:") ||
		strings.HasSuffix(lower, ".sqlite") || strings.HasSuffix(lower, ".db") {
		return Target{Engine: EngineSQLite}
	}
	if scheme, _, ok := strings.Cut(raw, "://"); ok {
		engine := engineName(scheme)
		u, err := url.Parse(raw)
		if engine == "" || engine == EngineSQLite || err != nil {
			return Target{}
		}
		t := Target{Engine: engine, Host: u.Hostname(), Name: strings.TrimPrefix(u.Path, "/")}
		if u.User != nil {
			t.User = u.User.Username()
			t.Password, _ = u.User.Password()
		}
		t.Port, _ = strconv.Atoi(u.Port())
		if t.Port == 0 {
			t.Port = defaultPort(engine)
		}
		q := u.Query()
		if engine == EnginePostgres {
			t.TLS = q.Get("sslmode")
		} else {
			t.TLS = q.Get("tls")
		}
		return t
	}
	if m := goMySQL.FindStringSubmatch(raw); m != nil {
		t := Target{Engine: EngineMariaDB, User: m[1], Password: m[2], Name: m[4]}
		if h, p, err := net.SplitHostPort(m[3]); err == nil {
			t.Host = h
			t.Port, _ = strconv.Atoi(p)
		} else {
			t.Host = m[3]
		}
		if t.Port == 0 {
			t.Port = defaultPort(EngineMariaDB)
		}
		if q, err := url.ParseQuery(m[5]); err == nil {
			t.TLS = q.Get("tls")
		}
		return t
	}
	// libpq "host=... dbname=..." form.
	if kv := parseKeyValue(raw); kv["host"] != "" || kv["dbname"] != "" {
		t := Target{Engine: EnginePostgres, Host: kv["host"], Name: kv["dbname"], User: kv["user"], Password: kv["password"], TLS: kv["sslmode"]}
		t.Port, _ = strconv.Atoi(kv["port"])
		if t.Port == 0 {
			t.Port = defaultPort(EnginePostgres)
		}
		return t
	}
	return Target{Engine: connection}
}

var keyValue = regexp.MustCompile(`([a-z_]+)\s*=\s*('(?:[^'\\]|\\.)*'|\S+)`)

func parseKeyValue(raw string) map[string]string {
	out := map[string]string{}
	for _, m := range keyValue.FindAllStringSubmatch(raw, -1) {
		v := m[2]
		if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
			v = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(v[1 : len(v)-1])
		}
		out[m[1]] = v
	}
	return out
}
