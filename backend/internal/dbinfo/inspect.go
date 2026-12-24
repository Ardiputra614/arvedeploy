package dbinfo

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Status of a database. Only these fixed words reach the dashboard: driver
// errors can repeat connection details.
const (
	StatusOK          = "ok"
	StatusAuth        = "auth"        // user or password refused
	StatusMissing     = "missing"     // the server answers, the database does not exist
	StatusUnreachable = "unreachable" // anything else: down, firewall, TLS
	StatusUnchecked   = "unchecked"   // not enough to connect with, or SQLite
)

// Result is what a connection could read. SizeBytes is -1 when unknown.
type Result struct {
	Status    string
	SizeBytes int64
}

const connectTimeout = 5 * time.Second

var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]*[A-Za-z0-9])?\.?$`)

// checkable refuses everything but a plain TCP address with credentials.
// A socket path would sign in as the panel's own system user, and an empty
// user or password would make the driver look for the panel's own.
func checkable(t Target) bool {
	if t.Engine != EnginePostgres && t.Engine != EngineMariaDB {
		return false
	}
	if net.ParseIP(t.Host) == nil && !hostName.MatchString(t.Host) {
		return false
	}
	return t.Port > 0 && t.Port <= 65535 && t.User != "" && t.Password != "" && t.Name != ""
}

// Inspect connects with the project's own credentials, reads the database
// size, and disconnects.
func Inspect(ctx context.Context, t Target) Result {
	if !checkable(t) {
		return Result{Status: StatusUnchecked, SizeBytes: -1}
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	var size int64
	var err error
	if t.Engine == EnginePostgres {
		size, err = postgresSize(ctx, t)
	} else {
		size, err = mariadbSize(ctx, t)
	}
	if err != nil {
		return Result{Status: classify(err), SizeBytes: -1}
	}
	return Result{Status: StatusOK, SizeBytes: size}
}

// PostgresConfig builds the connection from separate fields. The project's
// string is never handed to the driver, so it cannot name files to read
// (sslkey, passfile, service).
func PostgresConfig(t Target) (*pgx.ConnConfig, error) {
	mode := strings.ToLower(t.TLS)
	switch mode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		mode = "prefer"
	}
	u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), Path: "/postgres",
		RawQuery: "sslmode=" + mode}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, err
	}
	cfg.User, cfg.Password, cfg.Database = t.User, t.Password, t.Name
	// No prepared statements, which some connection poolers refuse.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	return cfg, nil
}

func postgresSize(ctx context.Context, t Target) (int64, error) {
	cfg, err := PostgresConfig(t)
	if err != nil {
		return 0, err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var size int64
	err = conn.QueryRow(ctx, "SELECT pg_database_size(current_database())").Scan(&size)
	return size, err
}

func mariadbConfig(t Target) *mysql.Config {
	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	cfg.User, cfg.Passwd, cfg.DBName = t.User, t.Password, t.Name
	cfg.Timeout = connectTimeout
	cfg.ReadTimeout = connectTimeout
	cfg.WriteTimeout = connectTimeout
	switch strings.ToLower(t.TLS) {
	case "true":
		cfg.TLS = &tls.Config{ServerName: t.Host, MinVersion: tls.VersionTLS12}
	case "skip-verify":
		cfg.TLSConfig = "skip-verify"
	case "false":
	default:
		if !t.Local() {
			cfg.TLSConfig = "preferred"
		}
	}
	return cfg
}

func mariadbSize(ctx context.Context, t Target) (int64, error) {
	connector, err := mysql.NewConnector(mariadbConfig(t))
	if err != nil {
		return 0, err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	var size int64
	err = db.QueryRowContext(ctx,
		"SELECT CAST(COALESCE(SUM(data_length + index_length), 0) AS SIGNED) FROM information_schema.tables WHERE table_schema = DATABASE()").Scan(&size)
	return size, err
}

func classify(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "28000", "28P01":
			return StatusAuth
		case "3D000":
			return StatusMissing
		}
		return StatusUnreachable
	}
	var my *mysql.MySQLError
	if errors.As(err, &my) {
		switch my.Number {
		case 1045:
			return StatusAuth
		case 1044, 1049:
			return StatusMissing
		}
	}
	return StatusUnreachable
}
