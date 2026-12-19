// Package pgtest provides throwaway PostgreSQL databases for tests.
//
// If CLAUDAM_TEST_DATABASE_URL points at a server (any database on it), each test
// gets a fresh database there. Otherwise one postgres:17-alpine container is
// started per test process with Docker and removed at exit. Tests are skipped
// when neither is available.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	once      sync.Once
	serverURL string
	startErr  error
	container string
)

func start() {
	if u := os.Getenv("CLAUDAM_TEST_DATABASE_URL"); u != "" {
		serverURL = u
		return
	}
	if err := exec.Command("docker", "info").Run(); err != nil {
		startErr = fmt.Errorf("no CLAUDAM_TEST_DATABASE_URL and docker unavailable: %v", err)
		return
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	container = "claudam-pgtest-" + hex.EncodeToString(b)
	out, err := exec.Command("docker", "run", "-d", "--rm", "--name", container, "-e", "POSTGRES_PASSWORD=test",
		"-e", "POSTGRES_USER=claudam", "-p", "127.0.0.1::5432", "postgres:17-alpine",
		"-c", "fsync=off", "-c", "full_page_writes=off").CombinedOutput()
	if err != nil {
		startErr = fmt.Errorf("docker run: %v: %s", err, out)
		return
	}
	port, err := exec.Command("docker", "port", container, "5432/tcp").Output()
	if err != nil {
		startErr = err
		return
	}
	hostPort := strings.TrimSpace(strings.Split(string(port), "\n")[0])
	serverURL = "postgres://claudam:test@" + hostPort + "/postgres?sslmode=disable"
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, err := pgx.Connect(ctx, serverURL)
		if err == nil {
			err = c.Ping(ctx)
			c.Close(ctx)
		}
		cancel()
		if err == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	startErr = fmt.Errorf("postgres container did not become ready")
}

// Stop removes the container started by this process and its anonymous
// volume, which docker run --rm does not remove after rm -f (call from
// TestMain).
func Stop() {
	if container != "" {
		_ = exec.Command("docker", "rm", "-f", "-v", container).Run()
	}
}

// URL returns the URL of a fresh, empty database.
func URL(t testing.TB) string {
	t.Helper()
	once.Do(start)
	if startErr != nil {
		t.Skip("postgres unavailable: ", startErr)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "t_" + hex.EncodeToString(b)
	ctx := context.Background()
	c, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), serverURL)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(context.Background())
		}
	})
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}
