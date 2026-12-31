package serverbackup

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// AsPostgres runs SQL as the server's PostgreSQL superuser over the local
// socket and returns the unaligned output. The SQL goes through stdin, never
// the process arguments. Only root can do this.
func AsPostgres(ctx context.Context, sql string) (string, error) {
	cmd := exec.CommandContext(ctx, "runuser", "-u", "postgres", "--",
		"psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-d", "postgres")
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(sql)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("psql: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}
