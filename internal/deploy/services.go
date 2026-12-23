package deploy

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"claudam/internal/pki"
)

// The work VM services from outside (09 §15): the certificates between
// Cloudflare and the host, and turning the sites in the release's
// host/services.caddy on and off.

// servicesDir is where their files are in the local key directory (KEYS).
// The three that go to the host have the same names in /etc/claudam-web.
const (
	servicesDir    = "services"
	originKeyFile  = "service-origin.key"
	originCSRFile  = "service-origin.csr"
	originCertFile = "service-origin.crt" // signed by Cloudflare, saved by the owner
	pullKeyFile    = "service-origin-pull.key"
	pullCertFile   = "service-origin-pull.crt"
	pullCAFile     = "service-origin-pull-ca.crt"
)

// pullValidity is that of the client certificate Cloudflare shows and of
// its CA: as long as Cloudflare's own origin certificates.
const pullValidity = 15 * 365 * 24 * time.Hour

// checkName is a name below the service domain that is no tenant's: it
// does not split into a tenant and a port (03 §4.11).
const checkName = "services-check"

// ServicesCert prepares the certificates (09 §15.3 step 1), all on this
// computer: the key and signing request of the origin certificate, and the
// client certificate Cloudflare shows to the host, from a CA whose key is
// never written down. What is there is kept: a certificate may already
// have been made from it.
func ServicesCert(cfg Config, out io.Writer, now time.Time) error {
	if st, err := os.Stat(cfg.Keys); err != nil || !st.IsDir() {
		return fmt.Errorf("KEYS %s is not a directory", cfg.Keys)
	}
	dir := filepath.Join(cfg.Keys, servicesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := func(f string) string { return filepath.Join(dir, f) }
	wildcard := "*." + cfg.Domain

	fmt.Fprintf(out, "== [1/2] origin certificate for %s: key and signing request\n", wildcard)
	key, err := os.ReadFile(name(originKeyFile))
	switch {
	case err == nil:
		fmt.Fprintf(out, "  = %s\n", name(originKeyFile))
	case errors.Is(err, os.ErrNotExist):
		if key, _, err = pki.NewKeyAndCSR(wildcard); err != nil {
			return err
		}
		if err := writePrivate(name(originKeyFile), key); err != nil {
			return err
		}
		fmt.Fprintf(out, "  + %s (not shown)\n", name(originKeyFile))
	default:
		return err
	}
	csr, err := os.ReadFile(name(originCSRFile))
	if err != nil || !csrOf(csr, key, wildcard) {
		if csr, err = pki.CSRFromKey(key, wildcard); err != nil {
			return fmt.Errorf("%s: %w", name(originKeyFile), err)
		}
		if err := writePrivate(name(originCSRFile), csr); err != nil {
			return err
		}
		fmt.Fprintf(out, "  + %s\n", name(originCSRFile))
	}

	fmt.Fprintf(out, "\n== [2/2] client certificate for Cloudflare's authenticated origin pulls\n")
	if _, err := checkPull(dir, now); err == nil {
		fmt.Fprintf(out, "  = %s, its key and its CA\n", name(pullCertFile))
	} else {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w; move the three service-origin-pull files away to make new ones, and upload those", err)
		}
		ca, err := pki.NewCA("claudam origin pull CA", pullValidity, now)
		if err != nil {
			return err
		}
		leaf, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "claudam origin pull", Usage: pki.ClientAuth, Validity: pullValidity}, now)
		if err != nil {
			return err
		}
		for _, f := range []struct {
			name string
			data []byte
		}{{pullCAFile, ca.CertPEM}, {pullCertFile, leaf.CertPEM}, {pullKeyFile, leaf.KeyPEM}} {
			if err := writePrivate(name(f.name), f.data); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "  + %s, %s (not shown), %s; the CA's own key was not kept\n", name(pullCertFile), pullKeyFile, pullCAFile)
	}

	fmt.Fprintf(out, `
next, in Cloudflare's dashboard for %[1]s (09 §15.3):
  1. SSL/TLS, Origin Server, Create Certificate: "Use my private key and CSR", with the request
     below; the only hostname is %[2]s (remove %[1]s itself); 15 years.
     Save the signed certificate as %[3]s
  2. the same page, Authenticated Origin Pulls, zone level: upload
     %[4]s and %[5]s, then switch it on.
  3. claudam-deploy services-on

%[6]s`, cfg.Domain, wildcard, name(originCertFile), name(pullCertFile), name(pullKeyFile), csr)
	return nil
}

// csrOf reports whether csrPEM is a request of keyPEM's key for cn.
func csrOf(csrPEM, keyPEM []byte, cn string) bool {
	b, _ := pem.Decode(csrPEM)
	k, _ := pem.Decode(keyPEM)
	if b == nil || k == nil {
		return false
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil || csr.CheckSignature() != nil || csr.Subject.CommonName != cn {
		return false
	}
	key, err := x509.ParsePKCS8PrivateKey(k.Bytes)
	if err != nil {
		return false
	}
	pub, ok := key.(interface{ Public() crypto.PublicKey })
	if !ok {
		return false
	}
	eq, ok := csr.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	return ok && eq.Equal(pub.Public())
}

// checkPull reads the pull certificate's CA and checks the pair Cloudflare
// was given against it.
func checkPull(dir string, now time.Time) (caPEM []byte, err error) {
	var pems [3][]byte
	for i, f := range []string{pullCAFile, pullCertFile, pullKeyFile} {
		if pems[i], err = os.ReadFile(filepath.Join(dir, f)); err != nil {
			return nil, err
		}
	}
	ca, err := pki.ParseCert(pems[0])
	if err != nil || !ca.IsCA {
		return nil, fmt.Errorf("%s is not a CA certificate", filepath.Join(dir, pullCAFile))
	}
	if err := pki.SignedBy(pems[1], pems[0], pki.ClientAuth, now); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, pullCertFile), err)
	}
	if !pki.KeyMatches(pems[1], pems[2]) {
		return nil, fmt.Errorf("%s is not the key of %s", filepath.Join(dir, pullKeyFile), pullCertFile)
	}
	return certPEM(ca), nil
}

func certPEM(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}

// checkOrigin checks the certificate Cloudflare signed (09 §15.3 step 5):
// for the wildcard name only, for this key, valid now. With the domain
// itself in it Caddy would take it for the web admin too and stop renewing
// that one's.
func checkOrigin(cert, key []byte, domain string, now time.Time) (*x509.Certificate, error) {
	c, err := pki.ParseCert(bytes.TrimSpace(cert))
	if err != nil {
		return nil, errors.New("it holds no PEM certificate")
	}
	wildcard := "*." + domain
	names := slices.Clone(c.DNSNames)
	for _, ip := range c.IPAddresses {
		names = append(names, ip.String())
	}
	// Caddy matches the common name as well.
	if cn := c.Subject.CommonName; domainRE.MatchString(strings.TrimPrefix(strings.ToLower(cn), "*.")) && !slices.Contains(names, cn) {
		names = append(names, cn)
	}
	if len(names) != 1 || !strings.EqualFold(names[0], wildcard) {
		return nil, fmt.Errorf("it is for %s; it must be for %s only: create it again with that one hostname", orNone(strings.Join(names, ", ")), wildcard)
	}
	if !pki.KeyMatches(certPEM(c), key) {
		return nil, fmt.Errorf("it does not belong to %s: it was made from another signing request", originKeyFile)
	}
	if now.After(c.NotAfter) {
		return nil, fmt.Errorf("it expired on %s", c.NotAfter.UTC().Format(time.DateOnly))
	}
	if now.Before(c.NotBefore) {
		return nil, fmt.Errorf("it is not valid before %s", c.NotBefore.UTC().Format(time.RFC3339))
	}
	return c, nil
}

// ServicesOn checks the certificates here and turns the services on (09
// §15.3 step 5).
func (d *Deployer) ServicesOn(ctx context.Context) error {
	if d.currentVersion() == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current)")
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	const total = 3
	dir := filepath.Join(d.Cfg.Keys, servicesDir)
	d.section(fmt.Sprintf("[1/%d] certificates in %s", total, dir))
	now := time.Now()
	key, err := os.ReadFile(filepath.Join(dir, originKeyFile))
	if err != nil {
		return fmt.Errorf("%w; first claudam-deploy services-cert (09 §15.3)", err)
	}
	cert, err := os.ReadFile(filepath.Join(dir, originCertFile))
	if err != nil {
		return fmt.Errorf("the certificate Cloudflare signed: %w (09 §15.3 step 2)", err)
	}
	origin, err := checkOrigin(cert, key, d.Cfg.Domain, now)
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(dir, originCertFile), err)
	}
	ca, err := checkPull(dir, now)
	if err != nil {
		return err
	}
	d.printf("  = the origin certificate is for *.%s only, belongs to the key, and expires on %s\n", d.Cfg.Domain, origin.NotAfter.UTC().Format(time.DateOnly))

	// Only the certificate itself goes to the host: the saved file may hold
	// more than that.
	tarball, err := tarKeys([]keyFile{{name: originCertFile, mode: 0o644, data: certPEM(origin)},
		{name: originKeyFile, mode: 0o640, data: key}, {name: pullCAFile, mode: 0o644, data: ca}})
	if err != nil {
		return err
	}
	since := time.Now()
	if _, err := d.step(ctx, 2, total, hostWebDir+", CLAUDAM_SERVICE_DOMAIN, restart",
		script{vars: [][2]string{{"domain", d.Cfg.Domain}}, body: scriptServicesOn},
		runOpts{stdin: bytes.NewReader(tarball), stdinNote: "the origin certificate, its key and the CA of the pull certificate as a tar stream"}); err != nil {
		return err
	}
	d.section(fmt.Sprintf("[3/%d] both services run", total))
	if _, err := d.waitVersion(ctx, d.api(token), d.currentVersion(), since); err != nil {
		return fmt.Errorf("%w; claudam-deploy services-off undoes this", err)
	}
	d.printf("\nthe work VM services are on. Next: the proxied * record in Cloudflare, then claudam-deploy services-check (09 §15.3)\n")
	return nil
}

// ServicesOff turns them off (09 §15.6).
func (d *Deployer) ServicesOff(ctx context.Context) error {
	if d.currentVersion() == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current)")
	}
	_, err := d.step(ctx, 1, 1, "remove "+hostWebDir+" and CLAUDAM_SERVICE_DOMAIN, restart", script{body: scriptServicesOff}, runOpts{})
	return err
}

// servicesState is what scriptServicesState printed.
type servicesState struct {
	dir, domain  string
	files, units map[string]string
	ranges       []netip.Prefix
}

func parseServicesState(out string) servicesState {
	s := servicesState{files: map[string]string{}, units: map[string]string{}}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "dir":
			s.dir = v
		case "domain":
			s.domain = v
		case "file":
			f, m, _ := strings.Cut(v, " ")
			s.files[f] = m
		case "unit":
			u, st, _ := strings.Cut(v, " ")
			s.units[u] = st
		case "range":
			if p, err := netip.ParsePrefix(v); err == nil {
				s.ranges = append(s.ranges, p)
			}
		}
	}
	return s
}

// installed reports what keeps the services from being on, or "".
func (s servicesState) installed(domain string) string {
	var bad []string
	if s.dir != "root:claudam-web 750" {
		bad = append(bad, fmt.Sprintf("%s is %s", hostWebDir, orNone(s.dir)))
	}
	for _, f := range []string{"services.caddy", originCertFile, originKeyFile, pullCAFile} {
		want := "root:claudam-web 644"
		if f == originKeyFile {
			want = "root:claudam-web 640"
		}
		if s.files[f] != want {
			bad = append(bad, fmt.Sprintf("%s is %s", f, orNone(s.files[f])))
		}
	}
	if s.domain != domain {
		bad = append(bad, "CLAUDAM_SERVICE_DOMAIN is "+orNone(s.domain))
	}
	for _, u := range []string{"claudam-control", "claudam-web"} {
		if s.units[u] != "active" {
			bad = append(bad, fmt.Sprintf("%s is %s", u, orNone(s.units[u])))
		}
	}
	return strings.Join(bad, "; ")
}

// judgeCloudflare passes when the name resolves and only to addresses in
// ranges; it returns an IPv4 one to connect to.
func judgeCloudflare(out string, ranges []netip.Prefix) (addr string, ok bool, detail string) {
	var got []string
	ok = true
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		k, v, _ := strings.Cut(l, "=")
		if k == "error" {
			return "", false, "does not resolve: " + v
		}
		ip, err := netip.ParseAddr(v)
		if err != nil || contains(got, v) {
			continue
		}
		got = append(got, v)
		if !slices.ContainsFunc(ranges, func(p netip.Prefix) bool { return p.Contains(ip) }) {
			ok = false
		} else if addr == "" && ip.Is4() {
			addr = v
		}
	}
	if len(got) == 0 {
		return "", false, "does not resolve"
	}
	detail = strings.Join(got, " ")
	if !ok {
		return "", false, detail + ": not Cloudflare's; the * record must be proxied"
	}
	if addr == "" {
		return "", false, detail + ": no IPv4 address"
	}
	return addr, true, detail
}

func (d *Deployer) dial(ctx context.Context, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if d.Dial != nil {
		return d.Dial(ctx, "tcp", addr)
	}
	var nd net.Dialer
	return nd.DialContext(ctx, "tcp", addr)
}

// checkWebAdmin: the domain itself, straight to the host, has a
// certificate this computer trusts, from Let's Encrypt.
func (d *Deployer) checkWebAdmin(ctx context.Context) (bool, string) {
	c, err := d.dial(ctx, net.JoinHostPort(d.Cfg.Host, "443"))
	if err != nil {
		return false, err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	tc := tls.Client(c, &tls.Config{ServerName: d.Cfg.Domain, RootCAs: d.Roots, MinVersion: tls.VersionTLS12})
	if err := tc.HandshakeContext(ctx); err != nil {
		return false, err.Error()
	}
	leaf := tc.ConnectionState().PeerCertificates[0]
	issuer := strings.Join(append(slices.Clone(leaf.Issuer.Organization), leaf.Issuer.CommonName), " ")
	return slices.Contains(leaf.Issuer.Organization, "Let's Encrypt"),
		fmt.Sprintf("issued by %s, until %s", issuer, leaf.NotAfter.UTC().Format(time.DateOnly))
}

// checkDirect443: a service's name straight to the host's 443, without
// Cloudflare's client certificate, is refused for want of one.
func (d *Deployer) checkDirect443(ctx context.Context) (bool, string) {
	c, err := d.dial(ctx, net.JoinHostPort(d.Cfg.Host, "443"))
	if err != nil {
		return false, err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	name := checkName + "." + d.Cfg.Domain
	var shown []string
	tc := tls.Client(c, &tls.Config{ServerName: name, MinVersion: tls.VersionTLS13,
		InsecureSkipVerify: true, //nolint:gosec // only looks at who is refused; Cloudflare's origin CA is not a public one
		VerifyConnection: func(s tls.ConnectionState) error {
			shown = s.PeerCertificates[0].DNSNames
			return nil
		}})
	err = tc.HandshakeContext(ctx)
	if err == nil {
		// In TLS 1.3 the server judges the client's certificate after the
		// client is done: the refusal comes with the first read.
		_, _ = fmt.Fprintf(tc, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", name)
		_, err = tc.Read(make([]byte, 1))
	}
	if err == nil {
		return false, "it was answered without Cloudflare's client certificate"
	}
	if !contains(shown, "*."+d.Cfg.Domain) {
		return false, fmt.Sprintf("no certificate for *.%s was shown: %v", d.Cfg.Domain, err)
	}
	// "certificate required"; before TLS 1.3 the alert would not say.
	var oe *net.OpError
	if !errors.As(err, &oe) || oe.Op != "remote error" || !strings.Contains(err.Error(), "certificate") {
		return false, "broken off, but not for want of a client certificate: " + err.Error()
	}
	return true, "refused: " + err.Error()
}

// checkDirect80: straight to the host's 80, a connection is cut without a
// byte. open is false when nothing can connect there, which is as good.
func (d *Deployer) checkDirect80(ctx context.Context) (open, ok bool, detail string) {
	c, err := d.dial(ctx, net.JoinHostPort(d.Cfg.Host, "80"))
	if err != nil {
		return false, true, err.Error()
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s.%s\r\nConnection: close\r\n\r\n", checkName, d.Cfg.Domain)
	b := make([]byte, 64)
	n, err := c.Read(b)
	if n > 0 {
		line, _, _ := strings.Cut(string(b[:n]), "\r\n")
		return true, false, fmt.Sprintf("it answered %q", line)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true, false, "the connection stays open without an answer"
	}
	return true, true, "cut without an answer"
}

// checkThrough asks for a name nobody opened through Cloudflare at addr:
// the answer must be claudam-control's.
func (d *Deployer) checkThrough(ctx context.Context, addr string) (bool, string) {
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: d.Roots, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.dial(ctx, net.JoinHostPort(addr, "443"))
		}}
	hc := &http.Client{Transport: tr, Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+checkName+"."+d.Cfg.Domain+"/", nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	code := resp.Header.Get("X-Claudam-Error")
	detail := fmt.Sprintf("%d, X-Claudam-Error: %s, cf-cache-status: %s", resp.StatusCode, orNone(code), orNone(resp.Header.Get("Cf-Cache-Status")))
	switch {
	case strings.EqualFold(resp.Header.Get("Cf-Cache-Status"), "HIT"):
		return false, detail + ": from Cloudflare's cache; the cache rule is missing (09 §15.2)"
	case resp.StatusCode == http.StatusNotFound && code == "not_found":
		return true, detail
	case code == "" && resp.StatusCode >= 520:
		return false, detail + ": Cloudflare's own error; the origin certificate, the pull certificate or the SSL/TLS mode (09 §15.2 to §15.4)"
	}
	return false, detail
}

// ServicesCheck is the read-only check of 09 §15.3 step 7. Names are
// resolved on the host, not with this computer's resolver (09 §13.6 step
// 1); the connections are made from this computer, as anybody outside
// would.
func (d *Deployer) ServicesCheck(ctx context.Context) error {
	if d.currentVersion() == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current)")
	}
	d.section("check of the work VM services (read-only: nothing changes)")
	var failed []string
	item := func(ok bool, name, detail string) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			failed = append(failed, name)
		}
		d.printf("  [%s] %s: %s\n", mark, name, detail)
	}
	out, err := d.run(ctx, script{body: scriptServicesState}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("reading the host: %w", err)
	}
	st := parseServicesState(out)
	if bad := st.installed(d.Cfg.Domain); bad != "" {
		item(false, "installed on the host", bad)
		return errors.New("the work VM services are not on (claudam-deploy services-on, 09 §15.3)")
	}
	item(true, "installed on the host", hostWebDir+", CLAUDAM_SERVICE_DOMAIN="+st.domain+", both services active")

	resolve := func(name string) (string, error) {
		return d.run(ctx, script{vars: [][2]string{{"domain", name}}, body: scriptResolve}, runOpts{capture: true})
	}
	res, err := resolve(d.Cfg.Domain)
	if err != nil {
		return fmt.Errorf("resolving the domain on the host: %w", err)
	}
	ok, detail := judgeResolve(res, d.Cfg.Host)
	item(ok, d.Cfg.Domain+" resolves to HOST only", detail)
	if res, err = resolve(checkName + "." + d.Cfg.Domain); err != nil {
		return fmt.Errorf("resolving a service name on the host: %w", err)
	}
	edge, ok, detail := judgeCloudflare(res, st.ranges)
	item(ok, "*."+d.Cfg.Domain+" resolves to Cloudflare", detail)

	d.printf("  (this computer: connections to HOST's 443 and 80, and to Cloudflare)\n")
	ok, detail = d.checkWebAdmin(ctx)
	item(ok, "the web admin's certificate is from Let's Encrypt", detail)
	ok, detail = d.checkDirect443(ctx)
	item(ok, "a service's name straight to HOST:443 is refused", detail)
	open, ok, detail := d.checkDirect80(ctx)
	if open {
		item(ok, "HOST:80 is cut for anyone but Cloudflare", detail)
	} else {
		d.printf("  [-   ] HOST:80 cannot be reached (%s): fine unless a port takes http:// (09 §15.5)\n", detail)
	}
	if edge == "" {
		item(false, "a name nobody opened, through Cloudflare", "not tried: the name does not resolve to Cloudflare")
	} else {
		ok, detail = d.checkThrough(ctx, edge)
		item(ok, "a name nobody opened, through Cloudflare, is claudam-control's 404", detail)
	}
	if len(failed) > 0 {
		return fmt.Errorf("services check failed: %s", strings.Join(failed, "; "))
	}
	d.printf("\nservices check passed; log in to the web admin once more to be sure of it\n")
	return nil
}
