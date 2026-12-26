package app

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

// The web admin's sessions end when it gets another name (11 §2.4): the
// next start revokes the ones that began elsewhere. Read sessions, which
// begin on a local name, and sessions of the present name stay.
func TestSessionsEndWithTheName(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{DatabaseURL: pgtest.URL(t), KeysDir: filepath.Join(dir, "keys"), ArtifactsDir: filepath.Join(dir, "agents"),
		PublicHosts: []string{"Claudam.Example"}}
	open := func() *App {
		t.Helper()
		a, err := Open(t.Context(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := open()
	now := time.Now()
	if err := a.DB.Tx(t.Context(), func(tx pgx.Tx) error {
		for _, s := range []pg.Session{
			{ID: "main", Scope: "operate", Auth: pg.SessionAuthPassword, Host: "claudam.Example"},
			{ID: "admin", Scope: "operate", Auth: pg.SessionAuthPassword, Host: "admin.claudam.example"},
			{ID: "before", Scope: "operate", Auth: pg.SessionAuthPassword}, // from before the column
			{ID: "read", Scope: "read", Auth: pg.SessionAuthToken},
		} {
			s.TokenSHA256, s.Actor, s.CreatedAt, s.ExpiresAt = []byte(s.ID), "admin", now, now.Add(time.Hour)
			if err := pg.CreateSession(t.Context(), tx, s); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a.Close()

	live := func(a *App) map[string]bool {
		t.Helper()
		m := map[string]bool{}
		for _, id := range []string{"main", "admin", "before", "read"} {
			s, err := a.DB.SessionByHash(t.Context(), []byte(id))
			if err != nil {
				t.Fatal(err)
			}
			m[id] = s.RevokedAt == nil
		}
		return m
	}
	a = open()
	if got := live(a); !got["main"] || got["admin"] || got["before"] || !got["read"] {
		t.Errorf("a start on the same name: %v", got)
	}
	a.Close()

	cfg.PublicHosts = []string{"admin.claudam.example"}
	a = open()
	defer a.Close()
	if got := live(a); got["main"] || !got["read"] {
		t.Errorf("a start on another name: %v", got)
	}
}
