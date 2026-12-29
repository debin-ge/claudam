package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/mailer"
	"claudam/internal/control/portal"
	"claudam/internal/control/portalcfg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakesmtp"
)

// Background checks can finish logging after the HTTP server stops.
type portalLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *portalLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}
func (l *portalLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// The assembled control plane serves the portal, sends its mails with the
// account the operator stored, and follows the trial list (09 §16.3).
func TestPortalAssembled(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "pilot")
	listed, unlisted := "tester"+"@example.com", "stranger"+"@example.com"
	if err := os.WriteFile(list, []byte(listed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	smtp := fakesmtp.New(t, mailer.SecurityStartTLS)
	var log portalLog
	cfg := Config{DatabaseURL: pgtest.URL(t), KeysDir: filepath.Join(dir, "keys"), ArtifactsDir: filepath.Join(dir, "agents"),
		UserOrigin: "https://claudam.example", UserPilotEmailsFile: list, MailSender: &mailer.Sender{Roots: smtp.Roots}}

	type running struct {
		a    *App
		post func(path, body string) (int, string)
		stop func()
	}
	start := func() running {
		t.Helper()
		a, err := Open(t.Context(), cfg, slog.New(slog.NewTextHandler(&log, nil)))
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); _ = a.Serve(ctx, ln) }()
		return running{a: a,
			post: func(path, body string) (int, string) {
				t.Helper()
				r, err := http.NewRequest("POST", "http://"+ln.Addr().String()+portal.Prefix+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Host = "claudam.example"
				r.Header.Set("Origin", "https://claudam.example")
				r.Header.Set("Content-Type", "application/json")
				res, err := http.DefaultClient.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = res.Body.Close() }()
				b, _ := io.ReadAll(res.Body)
				return res.StatusCode, string(b)
			},
			stop: func() { cancel(); <-done; a.Close() },
		}
	}
	register := func(email string) string {
		return `{"email":` + strconv.Quote(email) + `,"termsVersion":"` + portal.TermsVersion + `"}`
	}

	r := start()
	if _, err := r.a.PortalSettings.SaveMail(t.Context(), portalcfg.MailInput{Host: "127.0.0.1", Port: smtp.Port, Security: "starttls",
		Username: fakesmtp.Username, Password: new(fakesmtp.Password), From: "no-reply" + "@claudam.example"}); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{unlisted, listed} {
		if code, body := r.post("/registrations", register(email)); code != 202 {
			t.Fatalf("%d %s", code, body)
		}
	}
	for deadline := time.Now().Add(20 * time.Second); len(smtp.Mails()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no mail")
		}
	}
	mails := smtp.Take()
	if len(mails) != 1 || mails[0].To != listed {
		t.Fatalf("mails %+v", mails)
	}
	_, _, text := mails[0].Parse(t)
	_, token, _ := strings.Cut(text, "#")
	token, _, _ = strings.Cut(token, "\n")
	complete := `{"token":"` + token + `","password":"a long enough password"}`
	r.stop()

	// The trial ends: the link mailed before is worth nothing, and
	// registration is closed (09 §16.3 step 7).
	cfg.UserPilotEmailsFile = ""
	r = start()
	if code, body := r.post("/registrations/complete", complete); code != 400 {
		t.Fatalf("an old link after the restart: %d %s", code, body)
	}
	if code, body := r.post("/registrations", register(listed)); code != 409 || !strings.Contains(body, "RegistrationClosed") {
		t.Fatalf("%d %s", code, body)
	}
	if _, err := r.a.PortalSettings.SetRegistration(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	r.stop()

	// A list that cannot be used starts all the same, closed to everybody.
	for _, content := range []string{"not an address\n", ""} {
		cfg.UserPilotEmailsFile = list
		if err := os.WriteFile(list, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		r = start()
		if code, body := r.post("/registrations", register(listed)); code != 409 {
			t.Errorf("list %q: %d %s", content, code, body)
		}
		if g, err := r.a.PortalSettings.Registration(t.Context()); err != nil || g.Open || g.PilotEnabled {
			t.Errorf("list %q: %+v %v", content, g, err)
		}
		r.stop()
	}
	if s := log.String(); strings.Contains(s, listed) || strings.Contains(s, "not an address") || strings.Contains(s, fakesmtp.Password) || strings.Contains(s, token) {
		t.Error("the log holds an address, the list, the password or a link")
	}
}
