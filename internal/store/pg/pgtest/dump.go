package pgtest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"claudam/internal/store/pg"
)

// pgTool runs a PostgreSQL client tool (pg_dump, psql) for the database at
// dbURL: inside the test container when there is one, else from PATH.
func pgTool(ctx context.Context, dbURL string, stdin io.Reader, stdout io.Writer, tool string, args ...string) error {
	u, err := url.Parse(dbURL)
	if err != nil {
		return err
	}
	db := strings.TrimPrefix(u.Path, "/")
	var cmd *exec.Cmd
	if container != "" {
		a := append([]string{"exec", "-i", container, tool, "-U", "claudam", "-d", db}, args...)
		cmd = exec.CommandContext(ctx, "docker", a...)
	} else {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s not installed", tool)
		}
		cmd = exec.CommandContext(ctx, tool, append([]string{"--dbname=" + dbURL}, args...)...)
	}
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %v: %s", tool, err, stderr.String())
	}
	return nil
}

// Dump returns a dumper writing a plain pg_dump of the database at dbURL,
// with the flags claudam-control uses (09 §8).
func Dump(dbURL string) func(ctx context.Context, w io.Writer) error {
	return func(ctx context.Context, w io.Writer) error {
		return pgTool(ctx, dbURL, nil, w, "pg_dump", pg.DumpFlags...)
	}
}

// Restore loads a plain SQL dump into a fresh database and returns its URL,
// as 09 §3.1 restores a backup (psql, stop at the first error).
func Restore(t testing.TB, sql []byte) string {
	t.Helper()
	u := URL(t)
	if err := pgTool(context.Background(), u, bytes.NewReader(sql), io.Discard, "psql", "-v", "ON_ERROR_STOP=1", "-q"); err != nil {
		t.Fatal(err)
	}
	return u
}
