package pg_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

// Migration 16 on a database in use: what is there stays, nobody owns a
// tenant yet, and registration is closed (05 §2.7, §2.8).
func TestMigrationPortal(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	db, err := pg.OpenAt(ctx, url, 15)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO tenants (id, phase, note, service_ports) VALUES ('abc123', 'Ready', 'kept', '[{"port":8080}]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddAudit(ctx, pg.Audit{Method: "POST", Path: "/x", ResultStatus: 200, Actor: "token"}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = pg.Open(ctx, url); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var note, state string
	var owner, next *string
	var version int64
	var release, open bool
	if err := db.Pool.QueryRow(ctx, `SELECT note, owner_user_id, next_owner_user_id, owner_version, ownership_state, power_release FROM tenants WHERE id = 'abc123'`).
		Scan(&note, &owner, &next, &version, &state, &release); err != nil {
		t.Fatal(err)
	}
	if note != "kept" || owner != nil || next != nil || version != 0 || state != "Unassigned" || release {
		t.Fatalf("tenant after the migration: %q %v %v %d %s %v", note, owner, next, version, state, release)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT registration_open FROM portal_settings`).Scan(&open); err != nil || open {
		t.Fatalf("registration open %v, %v", open, err)
	}
}

func addUser(t *testing.T, db *pg.DB, id, email string) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `INSERT INTO users (id, email, email_key, terms_version, terms_at) VALUES ($1, $2, $3, 'v1', now())`,
		id, email, pg.EmailKey(email)); err != nil {
		t.Fatal(err)
	}
}

// What the tables refuse by themselves, and what goes with a user.
func TestPortalConstraints(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	addUser(t, db, "usr_a", "Alice@example.com")
	addUser(t, db, "usr_b", "bob@example.com")
	must := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	refused := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err == nil {
			t.Errorf("%s accepted", what)
		}
	}
	refused("the same address in another case", `INSERT INTO users (id, email, email_key, terms_version, terms_at) VALUES ('usr_c', 'ALICE@example.com', $1, 'v1', now())`,
		pg.EmailKey("ALICE@example.com"))
	refused("a limit of 21", `UPDATE users SET tenant_limit = 21 WHERE id = 'usr_a'`)
	must(`INSERT INTO user_identities (provider, subject, user_id) VALUES ('google', 's1', 'usr_a')`)
	refused("a second Google account", `INSERT INTO user_identities (provider, subject, user_id) VALUES ('google', 's2', 'usr_a')`)
	refused("a Google account of two users", `INSERT INTO user_identities (provider, subject, user_id) VALUES ('google', 's1', 'usr_b')`)
	request := `INSERT INTO environment_requests (id, user_id, purpose, state, created_at) VALUES ($1, $2, 'p', $3, now())`
	must(request, "r1", "usr_a", "Rejected")
	must(request, "r2", "usr_a", "Pending")
	refused("a second pending request", request, "r3", "usr_a", "Pending")
	must(request, "r4", "usr_b", "Pending")
	must(`INSERT INTO tenants (id, phase, owner_user_id, ownership_state) VALUES ('old123', 'Purged', 'usr_a', 'Assigned')`)
	must(`INSERT INTO tenant_resets (tenant_id, host, user_id, at) VALUES ('old123', 'pve01', 'usr_a', now())`)
	must(`INSERT INTO user_sessions (id, token_sha256, user_id, created_at, last_used_at, expires_at, verified_at) VALUES ('s', 'x', 'usr_a', now(), now(), now(), now())`)
	must(`INSERT INTO mail_outbox (user_id, kind, next_at, created_at) VALUES ('usr_a', 'k', now(), now())`)
	refused("a second settings row", `INSERT INTO portal_settings (singleton) VALUES (false)`)

	must(`DELETE FROM users WHERE id = 'usr_a'`)
	for sql, want := range map[string]int{
		`SELECT count(*) FROM user_identities`:                                       0,
		`SELECT count(*) FROM user_sessions`:                                         0,
		`SELECT count(*) FROM mail_outbox`:                                           0,
		`SELECT count(*) FROM environment_requests WHERE user_id IS NULL`:            2,
		`SELECT count(*) FROM tenant_resets WHERE user_id IS NULL`:                   1,
		`SELECT count(*) FROM tenants WHERE owner_user_id IS NULL AND id = 'old123'`: 1,
	} {
		var n int
		if err := db.Pool.QueryRow(ctx, sql).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d %v, want %d", sql, n, err, want)
		}
	}
}

// Creating an account is all or nothing, and is decided when it happens,
// not when the link was mailed (03 §4.12).
func TestCreateUser(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	now := time.Now()
	acct := func(id, email, subject string) pg.NewUser {
		return pg.NewUser{User: pg.User{ID: id, Email: email, TermsVersion: "v1", CreatedAt: now}, GoogleSubject: subject,
			Session: pg.UserSession{ID: "s-" + id, TokenSHA256: []byte(id), UserID: id, CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
			Audit:   pg.Audit{Method: "POST", Path: "/x", ResultStatus: 201, Actor: "user:" + id}}
	}
	if err := db.CreateUser(ctx, acct("usr_a", "a@example.com", "")); !errors.Is(err, pg.ErrRegistrationClosed) {
		t.Fatalf("closed: %v", err)
	}
	pilot := acct("usr_a", "a@example.com", "g1")
	pilot.PilotOnly, pilot.InPilot = true, true
	if err := db.CreateUser(ctx, pilot); err != nil {
		t.Fatalf("on the trial's list: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE portal_settings SET registration_open = true`); err != nil {
		t.Fatal(err)
	}
	outside := acct("usr_b", "b@example.com", "")
	outside.PilotOnly = true
	if err := db.CreateUser(ctx, outside); !errors.Is(err, pg.ErrRegistrationClosed) {
		t.Fatalf("not on the trial's list: %v", err)
	}
	if err := db.CreateUser(ctx, acct("usr_c", "A@Example.com", "")); !errors.Is(err, pg.ErrEmailTaken) {
		t.Fatalf("address taken: %v", err)
	}
	if err := db.CreateUser(ctx, acct("usr_d", "d@example.com", "g1")); !errors.Is(err, pg.ErrIdentityInUse) {
		t.Fatalf("Google account taken: %v", err)
	}
	for table, want := range map[string]int{"users": 1, "user_identities": 1, "user_sessions": 1, "audit_log": 1} {
		var n int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d rows %v, want %d", table, n, err, want)
		}
	}
	u, err := db.UserByIdentity(ctx, "g1")
	if err != nil || u.ID != "usr_a" || !u.GoogleLinked || u.PasswordHash != nil {
		t.Fatalf("user by Google account: %+v %v", u, err)
	}
	// The only way to log in stays; with a password it can go.
	if err := db.UnlinkGoogle(ctx, "usr_a", pg.Audit{}); !errors.Is(err, pg.ErrLastLoginMethod) {
		t.Fatalf("unlink the only login method: %v", err)
	}
	// A password change keeps one session, a reset none.
	second := pg.UserSession{ID: "s2", TokenSHA256: []byte("s2"), UserID: "usr_a", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := db.LogIn(ctx, pg.Login{Session: second}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserPassword(ctx, pg.PasswordChange{UserID: "usr_a", Hash: "h1", KeepSession: "s2", At: now}); err != nil {
		t.Fatal(err)
	}
	if l, err := db.UserSessions(ctx, "usr_a", now, time.Hour); err != nil || len(l) != 1 || l[0].ID != "s2" {
		t.Fatalf("sessions after a password change: %+v %v", l, err)
	}
	// A login checked against the old password comes too late.
	old := "h0"
	second.ID, second.TokenSHA256 = "s3", []byte("s3")
	if err := db.LogIn(ctx, pg.Login{Session: second, PasswordHash: &old}); !errors.Is(err, pg.ErrCredentialChanged) {
		t.Fatalf("login with a password that changed: %v", err)
	}
	if err := db.UnlinkGoogle(ctx, "usr_a", pg.Audit{}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserPassword(ctx, pg.PasswordChange{UserID: "usr_a", Hash: "h2", At: now}); err != nil {
		t.Fatal(err)
	}
	if l, err := db.UserSessions(ctx, "usr_a", now, time.Hour); err != nil || len(l) != 0 {
		t.Fatalf("sessions after a reset: %+v %v", l, err)
	}
	if err := db.SetUserPassword(ctx, pg.PasswordChange{UserID: "usr_a", Hash: "h3", KeepSession: "s2", At: now}); !errors.Is(err, pg.ErrSessionEnded) {
		t.Fatalf("password change from an ended session: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET disabled_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := db.LogIn(ctx, pg.Login{Session: second}); !errors.Is(err, pg.ErrUserDisabled) {
		t.Fatalf("login to a disabled account: %v", err)
	}
}
