//go:build weblab

package weblab

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// moved is the host's Caddy after the web admin's move to adminDomain (11
// §2.4, 06 M14 "搬管理界面"), with the services on: their wildcard origin
// certificate covers that name, and it still gets a certificate of its own
// from the ACME CA; the main domain keeps the one it had and says that it is
// not open yet.
func moved(t *testing.T, hostweb string, roots *x509.CertPool) {
	t.Helper()
	var admin, main tls.ConnectionState
	deadline := time.Now().Add(90 * time.Second)
	for name, state := range map[string]*tls.ConnectionState{adminDomain: &admin, domain: &main} {
		for {
			c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", httpsAddr, &tls.Config{ServerName: name, RootCAs: roots})
			if err == nil {
				*state = c.ConnectionState()
				c.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no certificate of its own for %s: %v", name, err)
			}
			time.Sleep(time.Second)
		}
		if got := state.PeerCertificates[0].DNSNames; !slices.Equal(got, []string{name}) {
			t.Errorf("the certificate of %s is for %v", name, got)
		}
	}
	logs, _ := docker("logs", hostweb)
	obtained := ""
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, "certificate obtained successfully") {
			obtained += l + "\n"
		}
	}
	if !strings.Contains(logs, `"challenge_type":"tls-alpn-01"`) || !strings.Contains(obtained, adminDomain) || strings.Count(obtained, "\n") != 1 {
		t.Errorf("not exactly one certificate, for %s by TLS-ALPN-01:\n%s", adminDomain, obtained)
	}

	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, httpsAddr)
		}}}
	get := func(name, host, path, cookie string) answer {
		t.Helper()
		req, err := http.NewRequest("GET", "https://"+name+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s%s: %v", name, path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return answer{res.StatusCode, res.Header, b}
	}

	a := get(adminDomain, adminDomain, "/", "")
	if a.code != 200 || !strings.Contains(string(a.body), "/assets/") || a.hdr.Get("Strict-Transport-Security") != hsts {
		t.Errorf("the web admin's page: %d %v", a.code, a.hdr)
	}
	if a = get(adminDomain, adminDomain, "/api/v1/session/login-options", ""); a.code != 200 || !strings.Contains(string(a.body), "otp") {
		t.Errorf("claudam-control through the new name: %d %s", a.code, a.body)
	}

	for _, path := range []string{"/", "/api/v1/session/login-options", "/assets/x.js"} {
		a := get(domain, domain, path, "other=1")
		if a.code != 503 || !strings.Contains(string(a.body), "还没开放") || a.hdr.Get("Content-Type") != "text/html; charset=utf-8" ||
			a.hdr.Get("Cache-Control") != "no-store" || a.hdr.Get("Strict-Transport-Security") != hsts || !strings.HasPrefix(a.hdr.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("the main domain, %s: %d %v %s", path, a.code, a.hdr, a.body)
		}
		if v := a.hdr.Values("Set-Cookie"); len(v) != 0 {
			t.Errorf("the main domain sets %q without the old cookie", v)
		}
	}
	for _, cookie := range []string{"__Host-claudam_session=cls_old", "other=1; __Host-claudam_session=cls_old; x=2"} {
		v := get(domain, domain, "/", cookie).hdr.Values("Set-Cookie")
		if len(v) != 1 || v[0] != "__Host-claudam_session=; Path=/; Secure; SameSite=Strict; Max-Age=0" {
			t.Errorf("the old cookie in %q is not cleared: %q", cookie, v)
		}
	}

	for _, c := range [][2]string{{adminDomain, domain}, {domain, adminDomain}, {adminDomain, "127.0.0.1:7080"}, {domain, "127.0.0.1:7080"}} {
		if a := get(c[0], c[1], "/api/v1/status", ""); a.code != 421 {
			t.Errorf("SNI %s, Host %s: %d", c[0], c[1], a.code)
		}
	}
	// The main domain did not ask for another certificate: it is the one
	// from before the move.
	if admin.PeerCertificates[0].NotBefore.Before(main.PeerCertificates[0].NotBefore) {
		t.Errorf("the main domain's certificate is newer than the web admin's")
	}
}
