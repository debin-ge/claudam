package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/pki"
)

// svcDomain is newFake's.
const svcDomain = "claudam.example"

// secretLines are the lines of a PEM private key that must not show.
func secretLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, l := range strings.Split(string(b), "\n") {
		if len(l) >= 24 && !strings.HasPrefix(l, "-----") {
			s = append(s, l)
		}
	}
	if len(s) == 0 {
		t.Fatalf("%s holds no key", name)
	}
	return s
}

func noneOf(t *testing.T, where, text string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Errorf("%s shows a private key", where)
		}
	}
}

// servicesCert runs services-cert in a new key directory and returns its
// services/ folder and what was printed.
func servicesCert(t *testing.T, keysDir string) (dir, out string) {
	t.Helper()
	var b bytes.Buffer
	if err := ServicesCert(Config{Keys: keysDir, Domain: svcDomain}, &b, time.Now()); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(keysDir, servicesDir), b.String()
}

func readAll(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		m[e.Name()] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestServicesCert(t *testing.T) {
	keysDir := t.TempDir()
	dir, out := servicesCert(t, keysDir)
	files := readAll(t, dir)
	if len(files) != 5 {
		t.Fatalf("files: %d", len(files))
	}
	for f := range files {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, st.Mode(), err)
		}
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v %v", dir, st.Mode(), err)
	}
	if !strings.Contains(out, files[originCSRFile]) || !strings.Contains(out, filepath.Join(dir, originCertFile)) {
		t.Errorf("neither the request nor where to save the certificate is printed:\n%s", out)
	}
	for _, f := range []string{originKeyFile, pullKeyFile} {
		noneOf(t, "services-cert", out, secretLines(t, filepath.Join(dir, f)))
	}

	// The pull certificate: a leaf for client authentication, about 15
	// years; and no file holds its CA's key.
	now := time.Now()
	leaf, err := pki.ParseCert([]byte(files[pullCertFile]))
	if err != nil {
		t.Fatal(err)
	}
	if leaf.IsCA || leaf.NotAfter.Before(now.AddDate(14, 11, 0)) {
		t.Errorf("pull certificate: CA %v, until %s", leaf.IsCA, leaf.NotAfter)
	}
	if err := pki.SignedBy([]byte(files[pullCertFile]), []byte(files[pullCAFile]), pki.ClientAuth, now); err != nil {
		t.Error(err)
	}
	for f, data := range files {
		if strings.Contains(data, "PRIVATE KEY") && f != originKeyFile && f != pullKeyFile {
			t.Errorf("%s holds a private key", f)
		}
		if pki.KeyMatches([]byte(files[pullCAFile]), []byte(data)) {
			t.Errorf("%s is the CA's private key", f)
		}
	}

	// Again: nothing changes, the same request is printed.
	_, again := servicesCert(t, keysDir)
	for f, data := range readAll(t, dir) {
		if files[f] != data {
			t.Errorf("%s changed", f)
		}
	}
	if strings.Contains(again, "  + ") || !strings.Contains(again, files[originCSRFile]) {
		t.Errorf("the second run:\n%s", again)
	}
	// A lost request is made again from the same key; half a set of pull
	// files is made anew.
	for _, f := range []string{originCSRFile, pullKeyFile} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	servicesCert(t, keysDir)
	after := readAll(t, dir)
	if after[originKeyFile] != files[originKeyFile] || !csrOf([]byte(after[originCSRFile]), []byte(files[originKeyFile]), "*."+svcDomain) {
		t.Error("the request is not the kept key's")
	}
	if _, err := checkPull(dir, now); err != nil || after[pullCAFile] == files[pullCAFile] {
		t.Errorf("the pull files were not made anew: %v", err)
	}
	// A key that is not the pull certificate's is refused, not replaced.
	if err := os.WriteFile(filepath.Join(dir, pullKeyFile), []byte(files[pullKeyFile]), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ServicesCert(Config{Keys: keysDir, Domain: svcDomain}, io.Discard, now); err == nil {
		t.Error("a pull key of another certificate: accepted")
	}
	if err := ServicesCert(Config{Keys: filepath.Join(keysDir, "absent"), Domain: svcDomain}, io.Discard, now); err == nil {
		t.Error("KEYS that is not there: created")
	}
}

// signOrigin plays Cloudflare: it signs the request in dir.
func signOrigin(t *testing.T, dir string, cn string, names []string, validity time.Duration) []byte {
	t.Helper()
	ca, err := pki.NewCA("origin CA", 24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	csr, err := os.ReadFile(filepath.Join(dir, originCSRFile))
	if err != nil {
		t.Fatal(err)
	}
	c, err := pki.SignCSR(ca, csr, pki.LeafSpec{CommonName: cn, DNSNames: names, Usage: pki.ServerAuth, Validity: validity}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCheckOrigin(t *testing.T) {
	dir, _ := servicesCert(t, t.TempDir())
	other, _ := servicesCert(t, t.TempDir())
	key, err := os.ReadFile(filepath.Join(dir, originKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	const cn, year = "CloudFlare Origin Certificate", 365 * 24 * time.Hour
	wildcard := []string{"*." + svcDomain}
	for _, c := range []struct {
		name string
		cert []byte
		want string // "" when accepted
	}{
		{"good", signOrigin(t, dir, cn, wildcard, year), ""},
		{"with text around it", append([]byte("\n"), append(signOrigin(t, dir, cn, wildcard, year), "\n\n"...)...), ""},
		{"with the domain itself", signOrigin(t, dir, cn, []string{"*." + svcDomain, svcDomain}, year), "for *.claudam.example only"},
		{"the domain itself only", signOrigin(t, dir, cn, []string{svcDomain}, year), "for *.claudam.example only"},
		{"the domain as common name", signOrigin(t, dir, svcDomain, wildcard, year), "for *.claudam.example only"},
		{"another domain", signOrigin(t, dir, cn, []string{"*.other.example"}, year), "for *.claudam.example only"},
		{"no name", signOrigin(t, dir, cn, nil, year), "for *.claudam.example only"},
		{"another key", signOrigin(t, other, cn, wildcard, year), "does not belong to"},
		{"expired", signOrigin(t, dir, cn, wildcard, -time.Minute), "expired"},
		{"the request saved instead", []byte(readAll(t, dir)[originCSRFile]), "no PEM certificate"},
		{"empty", nil, "no PEM certificate"},
	} {
		_, err := checkOrigin(c.cert, key, svcDomain, time.Now())
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	early := time.Now().Add(-48 * time.Hour)
	if _, err := checkOrigin(signOrigin(t, dir, cn, wildcard, year), key, svcDomain, early); err == nil {
		t.Error("not valid yet: accepted")
	}
}

// installedFacts makes the fake host one with a release on it.
func installedFacts(t *testing.T, d *Deployer) {
	t.Helper()
	if err := d.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.End)
	d.facts.current = "releases/a51b81b"
	if err := os.WriteFile(filepath.Join(d.Cfg.Keys, "admin.token"), []byte(strings.Repeat("t", 43)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestServicesOnSends: a certificate that does not fit never reaches the
// host; a good one goes on standard input with its key, and only there.
func TestServicesOnSends(t *testing.T) {
	d, f, out := newFake(t, func(s string, _ []byte) (string, int) {
		if strings.Contains(s, "caddy validate") {
			return "", 3 // stop there: hostlab has the rest
		}
		return "", 0
	})
	installedFacts(t, d)
	before := len(f.scripts)
	if err := d.ServicesOn(context.Background()); err == nil || !strings.Contains(err.Error(), "services-cert") {
		t.Fatalf("without the files: %v", err)
	}
	dir, _ := servicesCert(t, d.Cfg.Keys)
	if err := d.ServicesOn(context.Background()); err == nil || !strings.Contains(err.Error(), "the certificate Cloudflare signed") {
		t.Fatalf("without the certificate: %v", err)
	}
	save := func(b []byte) {
		if err := os.WriteFile(filepath.Join(dir, originCertFile), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	save(signOrigin(t, dir, "x", []string{"*." + svcDomain, svcDomain}, time.Hour))
	if err := d.ServicesOn(context.Background()); err == nil || !strings.Contains(err.Error(), originCertFile) {
		t.Fatalf("with the domain itself: %v", err)
	}
	if len(f.scripts) != before {
		t.Fatalf("%d scripts ran on the host for certificates that do not fit", len(f.scripts)-before)
	}

	// The owner pasted the key below the certificate: it stays here.
	good := signOrigin(t, dir, "x", []string{"*." + svcDomain}, time.Hour)
	key, err := os.ReadFile(filepath.Join(dir, originKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	save(append(bytes.Clone(good), key...))
	var ee *ExitError
	if err := d.ServicesOn(context.Background()); !errors.As(err, &ee) {
		t.Fatalf("got %v", err)
	}
	if len(f.scripts) != before+1 {
		t.Fatalf("%d scripts ran", len(f.scripts)-before)
	}
	got := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(f.stdins[before]))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		got[fmt.Sprintf("%s %o", h.Name, h.Mode)] = string(b)
	}
	ca, _ := os.ReadFile(filepath.Join(dir, pullCAFile))
	if len(got) != 3 || got["./service-origin.crt 644"] != string(good) || got["./service-origin.key 640"] != string(key) ||
		got["./service-origin-pull-ca.crt 644"] != string(ca) {
		t.Errorf("sent: %d files", len(got))
	}
	for _, k := range []string{originKeyFile, pullKeyFile} {
		secrets := secretLines(t, filepath.Join(dir, k))
		noneOf(t, "the output", out.String(), secrets)
		noneOf(t, "a script", strings.Join(f.scripts, "\n"), secrets)
	}
	noneOf(t, "the tar stream", string(f.stdins[before]), secretLines(t, filepath.Join(dir, pullKeyFile)))
}

// TestPlaceKeysLeavesServicesOut: the certificates of the services are not
// claudam-control's.
func TestPlaceKeysLeavesServicesOut(t *testing.T) {
	dir, files := keyFiles(t)
	want := listing(files)
	servicesCert(t, dir)
	all, err := readKeyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(files)+5 {
		t.Fatalf("%d files, want %d", len(all), len(files)+5)
	}
	d, f, _ := newFake(t, func(s string, in []byte) (string, int) {
		switch {
		case strings.Contains(s, "echo absent"):
			return "absent\n", 0
		case strings.Contains(s, "tar -x"):
			return want + "\n", 0
		}
		return "", 0
	})
	if _, err := d.placeKeys(context.Background(), 1, 1, all); err != nil {
		t.Fatal(err)
	}
	for _, in := range f.stdins {
		if bytes.Contains(in, []byte("service-origin")) {
			t.Error("the services' files were sent")
		}
	}
}

func TestJudgeCloudflare(t *testing.T) {
	ranges := parseServicesState("range=104.16.0.0/13\nrange=2606:4700::/32\nrange=nonsense\n").ranges
	if len(ranges) != 2 {
		t.Fatal(ranges)
	}
	for _, c := range []struct {
		out, addr string
		ok        bool
	}{
		{"A=104.21.3.4\nA=104.21.3.5\nAAAA=2606:4700::1\n", "104.21.3.4", true},
		{"AAAA=2606:4700::1\nA=104.21.3.4\n", "104.21.3.4", true},
		{"A=203.0.113.121\n", "", false},
		{"A=104.21.3.4\nA=203.0.113.121\n", "", false},
		{"A=198.18.0.7\n", "", false},
		{"AAAA=2606:4700::1\n", "", false},
		{"error=Name or service not known\n", "", false},
		{"", "", false},
	} {
		addr, ok, detail := judgeCloudflare(c.out, ranges)
		if addr != c.addr || ok != c.ok {
			t.Errorf("%q: %q %v (%s)", c.out, addr, ok, detail)
		}
	}
}

const servicesStateOut = `dir=root:claudam-web 750
file=services.caddy root:claudam-web 644
file=service-origin.crt root:claudam-web 644
file=service-origin.key root:claudam-web 640
file=service-origin-pull-ca.crt root:claudam-web 644
domain=claudam.example
unit=claudam-control active
unit=claudam-web active
range=104.16.0.0/13
`

func TestServicesInstalled(t *testing.T) {
	if bad := parseServicesState(servicesStateOut).installed(svcDomain); bad != "" {
		t.Error(bad)
	}
	for _, r := range [][2]string{
		{"dir=root:claudam-web 750", "dir="},
		{"service-origin.key root:claudam-web 640", "service-origin.key root:claudam-web 644"},
		{"services.caddy root:claudam-web 644", "services.caddy missing"},
		{"domain=claudam.example", "domain="},
		{"claudam-web active", "claudam-web failed"},
	} {
		if parseServicesState(strings.Replace(servicesStateOut, r[0], r[1], 1)).installed(svcDomain) == "" {
			t.Errorf("%s: installed", r[1])
		}
	}
}

// svcEdge plays what services-check connects to: the host's 443 and 80 and
// Cloudflare's edge, on ports of this computer.
type svcEdge struct {
	addrs map[string]string
}

func (e *svcEdge) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	to, ok := e.addrs[addr]
	if !ok {
		return nil, fmt.Errorf("dial tcp %s: connect: connection refused", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, to)
}

func TestServicesCheck(t *testing.T) {
	now := time.Now()
	// pki.NewCA sets only a common name; Let's Encrypt is recognized by
	// its organization.
	le := orgCA(t, "Let's Encrypt")
	elsewhere := orgCA(t, "Somebody Else")
	roots := x509.NewCertPool()
	roots.AddCert(le.cert)
	roots.AddCert(elsewhere.cert)
	originCA, err := pki.NewCA("origin CA", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := pki.IssueLeaf(originCA, pki.LeafSpec{CommonName: "x", DNSNames: []string{"*." + svcDomain}, Usage: pki.ServerAuth, Validity: time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	originCert, err := tls.X509KeyPair(origin.CertPEM, origin.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pullCA, err := pki.NewCA("pull CA", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pullCA.CertPEM)

	// host is the host's 443: the web admin's certificate for the domain,
	// the origin one with client certificates for everything else.
	host := func(web tls.Certificate, auth tls.ClientAuthType) string {
		srv := httptest.NewUnstartedServer(http.NotFoundHandler())
		srv.Config.ErrorLog = quietLog
		srv.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			if h.ServerName == svcDomain {
				return &tls.Config{Certificates: []tls.Certificate{web}}, nil
			}
			return &tls.Config{Certificates: []tls.Certificate{originCert}, ClientAuth: auth, ClientCAs: pool}, nil
		}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	edge := func(status int, header map[string]string) string {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != "services-check."+svcDomain {
				status = 400
			}
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
		}))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{elsewhere.leaf(t, "*."+svcDomain)}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	tcp := func(handle func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go handle(c)
			}
		}()
		return l.Addr().String()
	}
	const hostIP, edgeIP = "203.0.113.121", "104.21.3.4"
	web := le.leaf(t, svcDomain)
	notFound := map[string]string{"X-Claudam-Error": "not_found"}
	good := func() map[string]string {
		return map[string]string{
			hostIP + ":443": host(web, tls.RequireAndVerifyClientCert),
			hostIP + ":80":  tcp(func(c net.Conn) { _ = c.Close() }),
			edgeIP + ":443": edge(404, notFound),
		}
	}
	for _, c := range []struct {
		name   string
		change func(addrs map[string]string)
		state  string
		apex   string
		star   string
		failed string // the failed item, "" when the check passes
		detail string
	}{
		{name: "all well", detail: "[ok  ] HOST:80 is cut"},
		{name: "80 not let through", change: func(a map[string]string) { delete(a, hostIP+":80") }, detail: "[-   ] HOST:80 cannot be reached"},
		{name: "not on", state: strings.Replace(servicesStateOut, "domain=claudam.example", "domain=", 1), failed: "are not on"},
		{name: "the domain elsewhere", apex: "A=198.51.100.1\n", failed: "resolves to HOST only"},
		{name: "* not proxied", star: "A=" + hostIP + "\n", failed: "resolves to Cloudflare", detail: "not tried"},
		{name: "* missing", star: "error=Name or service not known\n", failed: "resolves to Cloudflare"},
		{name: "another CA for the web admin", change: func(a map[string]string) {
			a[hostIP+":443"] = host(elsewhere.leaf(t, svcDomain), tls.RequireAndVerifyClientCert)
		}, failed: "from Let's Encrypt", detail: "Somebody Else"},
		{name: "443 not reachable", change: func(a map[string]string) { delete(a, hostIP+":443") }, failed: "straight to HOST:443"},
		{name: "443 answers anybody", change: func(a map[string]string) { a[hostIP+":443"] = host(web, tls.NoClientCert) },
			failed: "straight to HOST:443", detail: "answered without Cloudflare's client certificate"},
		{name: "443 breaks off", change: func(a map[string]string) { a[hostIP+":443"] = tcp(func(c net.Conn) { _ = c.Close() }) },
			failed: "straight to HOST:443", detail: "no certificate for *.claudam.example was shown"},
		{name: "80 answers", change: func(a map[string]string) {
			a[hostIP+":80"] = tcp(func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 308 Permanent Redirect\r\n\r\n"); _ = c.Close() })
		}, failed: "HOST:80", detail: "308 Permanent Redirect"},
		{name: "Cloudflare's own error", change: func(a map[string]string) { a[edgeIP+":443"] = edge(526, nil) }, failed: "claudam-control's 404", detail: "Cloudflare's own error"},
		{name: "a 404 of somebody else", change: func(a map[string]string) { a[edgeIP+":443"] = edge(404, nil) }, failed: "claudam-control's 404"},
		{name: "cached", change: func(a map[string]string) {
			a[edgeIP+":443"] = edge(404, map[string]string{"X-Claudam-Error": "not_found", "CF-Cache-Status": "HIT"})
		}, failed: "claudam-control's 404", detail: "cache rule is missing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			state, apex, star := servicesStateOut, "A="+hostIP+"\n", "A="+edgeIP+"\n"
			for p, v := range map[*string]string{&state: c.state, &apex: c.apex, &star: c.star} {
				if v != "" {
					*p = v
				}
			}
			d, _, out := newFake(t, func(s string, _ []byte) (string, int) {
				switch {
				case strings.Contains(s, "echo \"dir="):
					return state, 0
				case strings.Contains(s, "domain='services-check."+svcDomain+"'"):
					return star, 0
				case strings.Contains(s, "domain='"+svcDomain+"'"):
					return apex, 0
				}
				t.Errorf("another script ran:\n%s", s)
				return "", 1
			})
			installedFacts(t, d)
			addrs := good()
			if c.change != nil {
				c.change(addrs)
			}
			d.Dial, d.Roots = (&svcEdge{addrs: addrs}).dial, roots
			err := d.ServicesCheck(context.Background())
			if c.failed == "" && err != nil || c.failed != "" && (err == nil || !strings.Contains(err.Error(), c.failed)) {
				t.Errorf("got %v\n%s", err, out)
			}
			if !strings.Contains(out.String(), c.detail) {
				t.Errorf("no %q in\n%s", c.detail, out)
			}
		})
	}
}

// quietLog drops the test servers' handshake errors: they are the point.
var quietLog = log.New(io.Discard, "", 0)

// orgCertAuthority is a CA with an organization, as public ones have.
type orgCertAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func orgCA(t *testing.T, org string) orgCertAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{Organization: []string{org}, CommonName: "R1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return orgCertAuthority{cert: cert, key: key}
}

func (a orgCertAuthority) leaf(t *testing.T, name string) tls.Certificate {
	t.Helper()
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, a.cert, a.key.Public(), a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: a.key}
}
