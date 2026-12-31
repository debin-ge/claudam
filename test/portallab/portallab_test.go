//go:build portallab

// Package portallab is the user portal end to end in real browsers (06 M14
// "整条路", "来源"; 12 §10, §11 item 2): the assembled control plane, both
// sets of pages from the web image behind a real Caddy with HTTPS, and
// Playwright with Chromium, Firefox and WebKit. The mail server and Google
// are fakes, and so is the host: this test reports what its agent would.
// The browser's part is in web/tenant/lab/.
//
// Run it with `make portallab`; it needs Docker Desktop (the containers
// reach this computer's 127.0.0.1 as host.docker.internal) and is not in ci.
// Nothing leaves this computer.
package portallab

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/control/app"
	"claudam/internal/control/commerce"
	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/googleid"
	"claudam/internal/control/keys"
	"claudam/internal/control/mailer"
	"claudam/internal/control/mockpay"
	"claudam/internal/control/portal"
	"claudam/internal/control/tenants"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakegoogle"
	"claudam/test/fakesmtp"
)

const (
	name        = "claudam-portallab"
	image       = "claudam-web:portallab"
	portalHost  = "claudam.example"
	adminHost   = "admin.claudam.example"
	otherHost   = "other.claudam.example"
	googleHost  = "accounts.google.example"
	host        = "metal-a"
	hostGateway = "host.docker.internal"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// lab is what the browser's tests ask of it.
type lab struct {
	t           *testing.T
	env         *ctltest.Env
	workHostKey string
	smtp        *fakesmtp.Server
	google      *fakegoogle.Server
	log         syncBuffer

	originAuth http.HandlerFunc // private handler, never served on the lab's HTTP listener
	addr       string           // of the control plane
	password   string           // of the operator and of every account
	secret     []byte           // of the operator's authenticator
	step       int64            // the last time step a code was used for
	later      atomic.Int64     // how far the portal's monotonic clock is ahead

	mails  []fakesmtp.Message
	tokens []string // mail links and codes, platform keys and origin credentials

	mu   sync.Mutex
	seen []request
}

// request is one the control plane got, as far as the tests look at it.
type request struct {
	Host    string   `json:"host"`
	Method  string   `json:"method"`
	Path    string   `json:"path"`
	Origin  string   `json:"origin"`
	Cookies []string `json:"cookies"`
	Status  int      `json:"status"`
}

func TestPortalLab(t *testing.T) {
	if out, err := docker("info"); err != nil {
		t.Fatalf("docker: %v %s", err, out)
	}
	playwright := os.Getenv("PLAYWRIGHT_IMAGE")
	if playwright == "" {
		t.Fatal("run it with `make portallab`")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := docker("build", "-q", "--build-arg", "VERSION=portallab", "-t", image, filepath.Join(root, "web")); err != nil {
		t.Fatalf("the web image: %v %s", err, out)
	}

	l := &lab{t: t, password: "pw-" + randomHex(12), smtp: fakesmtp.New(t, mailer.SecurityStartTLS), google: fakegoogle.New(t, time.Now)}
	control := l.control()
	commands, work := l.commands()

	_, _ = docker("rm", "-f", "-v", name)
	_, _ = docker("network", "rm", name)
	if out, err := docker("network", "create", name); err != nil {
		t.Fatalf("network: %v %s", err, out)
	}
	t.Cleanup(func() {
		_, _ = docker("rm", "-f", "-v", name)
		_, _ = docker("network", "rm", name)
	})
	dir := t.TempDir()
	certificate(t, dir)
	args := []string{"run", "-d", "--name", name, "--network", name, "--add-host", hostGateway + ":host-gateway"}
	for _, h := range []string{portalHost, adminHost, otherHost, googleHost} {
		args = append(args, "--network-alias", h)
	}
	args = append(args, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "LAB_CONTROL="+outside(control), "-e", "LAB_GOOGLE="+outside(strings.TrimPrefix(l.google.URL, "http://")),
		"-v", dir+":/lab:ro", "-v", filepath.Join(root, "test/portallab/Caddyfile")+":/etc/caddy/Caddyfile:ro", image)
	if out, err := docker(args...); err != nil {
		t.Fatalf("caddy: %v %s", err, out)
	}

	// The browsers. Their tests ask for things to happen here; those run on
	// this goroutine, where a test may fail.
	args = []string{"run", "--rm", "--init", "--ipc=host", "--name", name + "-browser", "--network", name, "--add-host", hostGateway + ":host-gateway",
		"-e", "CLAUDAM_LAB=http://" + outside(commands), "-v", filepath.Join(root, "web/tenant") + ":/w", "-w", "/w",
		playwright, "node", "node_modules/@playwright/test/cli.js", "test", "-c", "lab"}
	if only := os.Getenv("PORTALLAB_ONLY"); only != "" {
		args = append(args, "--project", only)
	}
	cmd := exec.Command("docker", args...) //nolint:gosec // the lab's own arguments
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	t.Cleanup(func() { _, _ = docker("rm", "-f", "-v", name+"-browser") })
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	for running := true; running; {
		select {
		case f := <-work:
			f()
		case err := <-done:
			if err != nil {
				t.Errorf("the browser's tests: %v", err)
			}
			running = false
		}
	}

	logs, err := docker("logs", name)
	if err != nil {
		t.Fatal(err)
	}
	if t.Failed() {
		t.Logf("claudam-control:\n%s\ncaddy:\n%s", last(l.log.String()), last(logs))
	}
	l.noSecrets(map[string]string{"claudam-control": l.log.String(), "Caddy": logs})
}

// control starts the assembled control plane, without the loops that call
// the hosts, and returns its address.
func (l *lab) control() string {
	t, dir := l.t, l.t.TempDir()
	cfg := app.Config{DatabaseURL: pgtest.URL(t), KeysDir: filepath.Join(dir, "keys"), ArtifactsDir: filepath.Join(dir, "agents"),
		PublicHosts: []string{adminHost}, UserOrigin: "https://" + portalHost, ServiceDomain: portalHost, UserContact: "help" + "@example.com",
		MailSender: &mailer.Sender{Roots: l.smtp.Roots},
		Google:     googleid.Endpoints{Auth: "https://" + googleHost + "/auth", Token: l.google.TokenURL()},
		TunePortal: func(p *portal.Server) {
			m, err := mockpay.New(t.Context(), p.DB, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			store := p.Store.(*commerce.Service)
			store.Providers = commerce.Only{Provider: m}
			p.TestCheckout = m.Checkout(store)
			_, err = p.DB.SaveProduct(t.Context(), "prd_month", 0, pg.ProductInput{Name: "测试环境", Amount: 1500, Currency: "USD", Months: 1, Published: true, AllowNew: true, AllowRenew: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.DB.Pool.Exec(t.Context(), "UPDATE commerce_settings SET sales=true,payments=true"); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			p.Mono = func() time.Duration { return time.Since(start) + time.Duration(l.later.Load()) }
		}}
	// Pre-create the lab keys so app.Open never prints a recovery key to stderr.
	if _, _, err := keys.Ensure(cfg.KeysDir, time.Now()); err != nil {
		t.Fatal(err)
	}
	a, err := app.Open(t.Context(), cfg, slog.New(slog.NewTextHandler(&l.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); a.Portal.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-stopped })

	l.env = ctltest.Attach(t, &ctltest.Env{DB: a.DB, Keys: a.Keys, Vault: a.Keys.Master, Sched: a.Sched, Tenants: a.Tenants, Status: a.Status,
		Routes: a.Routes, AccessPoints: a.API.AccessPoints})
	l.env.AddHost(host, 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	// New enough for ports to be opened (02 §7.4).
	l.env.AddGatewayTemplate(host, ctltest.GatewayTemplate, 1, gwapi.ServicesRecipeVersion)
	l.env.CreateAccessPoint(host, 1)
	l.env.AddProxies(10, 2)
	// The program reads the table when it starts; until then the entrance
	// answers 503.
	if err := a.Routes.Reload(ctx); err != nil {
		t.Fatal(err)
	}

	l.originAuth = a.API.OriginAuth
	api := a.API.Handler()
	l.addr = serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := request{Host: r.Host, Method: r.Method, Path: r.URL.Path, Origin: r.Header.Get("Origin"), Cookies: []string{}}
		for _, c := range r.Cookies() {
			s.Cookies = append(s.Cookies, c.Name)
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		api.ServeHTTP(rec, r)
		s.Status = rec.status
		l.mu.Lock()
		l.seen = append(l.seen, s)
		l.mu.Unlock()
	}))
	l.operator(l.addr)
	return l.addr
}

// entrance follows Caddy's two checks (03 §4.11). Only the private handler
// receives the user's key. test/weblab exercises the Caddy transport.
func (l *lab) entrance(id, port, key string) (any, error) {
	if key != "" {
		l.tokens = append(l.tokens, key)
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+l.addr+"/internal/service-route", nil)
	if err != nil {
		return nil, err
	}
	req.Host = "127.0.0.1:7080"
	req.Header.Set("X-Claudam-Service-Host", strings.ToLower(id)+port+"."+portalHost)
	req.Header.Set("X-Claudam-Service-Scheme", "https")
	req.Header.Set("X-Forwarded-Method", "GET")
	req.Header.Set("X-Forwarded-Uri", "/v1/models")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.Header.Get("Authorization") != "" {
		return nil, errors.New("credential on first pass")
	}
	if res.StatusCode != 200 {
		l.t.Logf("routing response %d", res.StatusCode)
		return res.StatusCode, nil
	}
	tag := res.Header.Get("X-Claudam-Origin")
	_, expected, origin, ok := l.env.Routes.SubscriptionTarget(id)
	if !ok || tag == "" || tag != expected || !origin.Valid() {
		return nil, errors.New("no validated binding")
	}
	l.tokens = append(l.tokens, origin.Key)
	private := httptest.NewRequest("GET", "/internal/origin", nil)
	private.Host = req.Host
	private.Header = req.Header.Clone()
	private.Header.Set("X-Claudam-Origin", tag)
	private.Header.Set("X-Api-Key", key)
	verdict := httptest.NewRecorder()
	l.originAuth(verdict, private)
	auth := verdict.Header().Get("Authorization")
	if verdict.Code == 200 {
		if auth != "Bearer "+origin.Key || auth == "Bearer "+key || verdict.Header().Get("Cache-Control") != "no-store" {
			return nil, errors.New("wrong credential for origin")
		}
	} else if auth != "" || strings.Contains(verdict.Body.String(), origin.Key) {
		return nil, errors.New("credential on rejection")
	}
	l.t.Logf("managed key check %d, caller key present %v", verdict.Code, key != "")
	return verdict.Code, nil
}

// operator sets the operator's password and authenticator with the admin
// token, as you do on this computer (03 §4.9).
func (l *lab) operator(addr string) {
	l.t.Helper()
	do := func(method, path string, body any) map[string]any {
		l.t.Helper()
		b, _ := json.Marshal(body)
		r, err := http.NewRequest(method, "http://"+addr+"/api/v1/system/admin-credential"+path, bytes.NewReader(b))
		if err != nil {
			l.t.Fatal(err)
		}
		r.Host = "127.0.0.1:7080"
		r.Header.Set("Authorization", "Bearer "+l.env.Keys.Token)
		r.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			l.t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var v map[string]any
		if err := json.NewDecoder(res.Body).Decode(&v); err != nil || res.StatusCode != http.StatusOK {
			l.t.Fatalf("%s admin-credential%s: %d %v", method, path, res.StatusCode, err)
		}
		return v
	}
	u, err := url.Parse(do("PUT", "", map[string]string{"password": l.password})["otpauthUri"].(string))
	if err != nil {
		l.t.Fatal("not an otpauth URI")
	}
	l.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(u.Query().Get("secret")))
	if err != nil {
		l.t.Fatal("the authenticator's secret is not base32")
	}
	do("POST", "/confirm", map[string]string{"code": l.code()})
}

// code is the authenticator's, for a time step not used before: each is
// taken once (03 §4.9).
func (l *lab) code() string {
	for {
		now := credential.Step(time.Now())
		if step := max(now-1, l.step+1); step <= now+1 {
			l.step = step
			return credential.Code(l.secret, step)
		}
		time.Sleep(time.Second)
	}
}

// commands is the browser's tests' way to what happens outside the
// browser. Each runs on the goroutine that reads the channel.
func (l *lab) commands() (addr string, work <-chan func()) {
	jobs := make(chan func())
	mux := http.NewServeMux()
	handle := func(path string, run func(in map[string]any) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			done := make(chan struct{})
			jobs <- func() {
				defer close(done)
				out, err := run(in)
				if err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(out)
			}
			<-done
		})
	}
	text := func(in map[string]any, key string) string { s, _ := in[key].(string); return s }
	handle("/operator", func(map[string]any) (any, error) {
		return map[string]any{"password": l.password, "code": l.code()}, nil
	})
	handle("/smtp", func(map[string]any) (any, error) {
		return map[string]any{"host": "127.0.0.1", "port": l.smtp.Port, "username": fakesmtp.Username, "password": fakesmtp.Password}, nil
	})
	handle("/google", func(map[string]any) (any, error) {
		return map[string]any{"clientId": fakegoogle.ClientID, "clientSecret": fakegoogle.ClientSecret}, nil
	})
	handle("/person", func(in map[string]any) (any, error) { l.google.Offer(in); return true, nil })
	handle("/mail", func(in map[string]any) (any, error) { return l.mail(text(in, "to"), text(in, "about")) })
	handle("/seen", func(map[string]any) (any, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		s := append([]request{}, l.seen...)
		l.seen = nil
		return s, nil
	})
	handle("/later", func(map[string]any) (any, error) { l.later.Add(int64(time.Hour)); return true, nil })
	// Move only the synthetic group's deadline. The real worker has to
	// revoke SSH and routes before the fake host sends a stopped report.
	handle("/expire", func(in map[string]any) (any, error) {
		id := text(in, "id")
		e := l.env
		if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenant_terms SET expires_at=now(),retain_until=now()+interval '7 days' WHERE tenant_id=$1 AND state='Active'`, id); err != nil {
			return nil, err
		}
		if err := e.Tenants.RunTerms(e.Ctx, true, false); err != nil {
			return nil, err
		}
		ap := e.AccessPoint(host)
		if _, ok := tenants.Account(&ap, id); ok || e.Spec(id).Work.Power != resources.PowerStopped {
			return nil, fmt.Errorf("expired environment still has access")
		}
		e.Deliver(host)
		gen := e.Gen(id)
		e.ReportStatus(host, resources.KindTenant, id, gen, resources.TenantReady, resources.TenantStatus{
			CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.TenantReady, Conditions: []resources.Condition{}}, EverReady: true,
			Work: &resources.WorkStatus{Power: "stopped", Incarnation: e.Spec(id).Work.Incarnation}})
		return true, nil
	})
	handle("/resume", func(in map[string]any) (any, error) {
		id := text(in, "id")
		e := l.env
		if e.Spec(id).Work.Power != resources.PowerRunning {
			return nil, fmt.Errorf("no restart requested")
		}
		var order, user string
		if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT d.renewal_id,o.user_id FROM tenant_terms d JOIN orders o ON o.id=d.renewal_id WHERE d.tenant_id=$1 AND d.state='Restoring'`, id).Scan(&order, &user); err != nil {
			return nil, err
		}
		if err := l.deliver(id); err != nil {
			return nil, err
		}
		if err := e.Tenants.Renew(e.Ctx, user, order); err != nil {
			return nil, err
		}
		return true, l.deliver(id)
	})
	handle("/deliver", func(in map[string]any) (any, error) { return true, l.deliver(text(in, "id")) })
	handle("/entrance", func(in map[string]any) (any, error) {
		return l.entrance(text(in, "id"), text(in, "port"), text(in, "key"))
	})
	handle("/gone", func(in map[string]any) (any, error) {
		id := text(in, "id")
		l.env.Deliver(host)
		l.env.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleted})
		return true, l.env.Status.OnPurged(l.env.Ctx, host, resources.KindTenant, id)
	})
	return serve(l.t, mux), jobs
}

// mail waits for a mail to an address about something and returns its text.
// Letters go at once, notifications within a minute.
func (l *lab) mail(to, about string) (any, error) {
	for end := time.Now().Add(75 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		l.mails = append(l.mails, l.smtp.Take()...)
		for i, m := range l.mails {
			_, subject, body := m.Parse(l.t)
			if m.To != to || !strings.Contains(subject, about) {
				continue
			}
			l.mails = append(l.mails[:i], l.mails[i+1:]...)
			for _, found := range regexp.MustCompile(`#([\w-]{43})|\b(\d{6})\b`).FindAllStringSubmatch(body, -1) {
				if found[1] != "" {
					l.tokens = append(l.tokens, found[1])
				}
			}
			return map[string]string{"text": body}, nil
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("no mail about %q; %d others wait", about, len(l.mails))
		}
	}
}

// deliver reports a tenant ready as it is declared now, its ports on the
// gateway and its account on the access point, as the agent does.
func (l *lab) deliver(id string) error {
	e := l.env
	e.Deliver(host)
	spec, gen := e.Spec(id), e.Gen(id)
	key, err := tenants.NewAccessHostKey(id)
	if err != nil {
		return err
	}
	if l.workHostKey == "" {
		l.workHostKey = strings.Join(strings.Fields(key.PublicLine)[:2], " ")
	}
	line := l.workHostKey
	installed := []resources.SoftwareProgress{}
	for _, it := range spec.Work.Software {
		installed = append(installed, resources.SoftwareProgress{Name: it.Name, Revision: it.Revision, State: resources.SoftwareDone})
	}
	steps := []resources.Condition{}
	for _, c := range []string{resources.CondGatewayFirewalled, resources.CondGatewayConfigured, resources.CondWorkSoftwareInstalled} {
		steps = append(steps, resources.Condition{Type: c, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: gen})
	}
	e.ReportStatus(host, resources.KindTenant, id, gen, resources.TenantReady, resources.TenantStatus{
		CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.TenantReady, Conditions: steps},
		EverReady:    true, EgressIP: "198.51.100.77",
		Work: &resources.WorkStatus{Incarnation: spec.Work.Incarnation, Power: "running", SSHHostKeys: []string{line},
			Software: installed}})
	e.Deliver(host)
	e.ReportAccessPoint(host, resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: "Ready"},
		Accounts: []resources.AccessAccountState{{Tenant: id, State: resources.AccountActive}}})
	return nil
}

// noSecrets: nothing secret of the whole run is in a log or in the audit
// log (06 M14).
func (l *lab) noSecrets(logs map[string]string) {
	l.t.Helper()
	if len(l.tokens) == 0 || len(l.google.Secrets()) == 0 {
		if !l.t.Failed() {
			l.t.Error("no link and no code of Google's was used; the check of the logs proves nothing")
		}
	}
	secrets := append([]string{l.password, l.env.Keys.Token, fakesmtp.Password, fakegoogle.ClientSecret, "PRIVATE KEY"}, l.tokens...)
	secrets = append(secrets, l.google.Secrets()...)
	for i, s := range secrets {
		for where, log := range logs {
			if strings.Contains(log, s) || strings.Contains(log, url.QueryEscape(s)) {
				l.t.Errorf("secret %d is in the log of %s", i, where)
			}
		}
		if n := l.env.Count(`SELECT count(*) FROM audit_log WHERE strpos(audit_log::text, $1) > 0`, s); n != 0 {
			l.t.Errorf("secret %d is in %d audit records", i, n)
		}
	}
}

// serve listens on 127.0.0.1 until the test ends.
func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// outside is an address on this computer as a container reaches it.
func outside(addr string) string {
	return strings.Replace(addr, "127.0.0.1", hostGateway, 1)
}

// recorder keeps the status of an answer.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// certificate writes a certificate of its own for every name of the lab.
func certificate(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: name}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		DNSNames: []string{portalHost, adminHost, otherHost, googleHost}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for file, block := range map[string]*pem.Block{"cert.pem": {Type: "CERTIFICATE", Bytes: der}, "key.pem": {Type: "PRIVATE KEY", Bytes: pkcs8}} {
		// Caddy runs as another user; the key is worth nothing outside.
		if err := os.WriteFile(filepath.Join(dir, file), pem.EncodeToMemory(block), 0o644); err != nil { //nolint:gosec // see above
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // see above
		t.Fatal(err)
	}
}

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput() //nolint:gosec // the lab's own arguments
	return string(out), err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// last is the end of a log.
func last(s string) string {
	const most = 12000
	if len(s) > most {
		return "…" + s[len(s)-most:]
	}
	return s
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
