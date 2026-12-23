package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/interop"
	testgrpc "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	hostIP   = "203.0.113.121"
	edgeIP   = "198.51.100.10" // inside the lab's stand-in for Cloudflare's ranges
	otherIP  = "192.0.2.50"    // outside them
	callerIP = "192.0.2.77"    // the caller Cloudflare reports in CF-Connecting-IP
)

// edge is a client the way Cloudflare's edge connects: by address, with the
// service's name as SNI and Host, and the origin-pull certificate.
type edge struct {
	from string // source address
	cert string // client certificate's file name, "" for none
	h2   bool
	dir  string
}

func (e edge) tls() *tls.Config {
	pool := x509.NewCertPool()
	b, err := os.ReadFile(e.dir + "/origin-ca.crt")
	must(err)
	pool.AppendCertsFromPEM(b)
	c := &tls.Config{RootCAs: pool}
	if p := os.Getenv("SSLKEYLOGFILE"); p != "" { // to read a capture afterwards
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		must(err)
		c.KeyLogWriter = f
	}
	if e.cert != "" {
		kp, err := tls.LoadX509KeyPair(e.dir+"/"+e.cert+".crt", e.dir+"/"+e.cert+".key")
		must(err)
		// Not Certificates: Go would drop one the server's CA list does not
		// name, and the check wants the server to see it.
		c.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &kp, nil }
	}
	return c
}

func (e edge) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	_, p, _ := net.SplitHostPort(addr)
	d := net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(e.from)}}
	return d.DialContext(ctx, "tcp", hostIP+":"+p)
}

func (e edge) client() *http.Client {
	p := new(http.Protocols)
	p.SetHTTP1(!e.h2)
	p.SetHTTP2(e.h2)
	return &http.Client{Transport: &http.Transport{DialContext: e.dial, TLSClientConfig: e.tls(), Protocols: p, MaxIdleConnsPerHost: 1000, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 100 * time.Second}
}

var pass, fail int

func ok(cond bool, name, format string, a ...any) {
	s := "ok  "
	if cond {
		pass++
	} else {
		fail++
		s = "FAIL"
	}
	fmt.Printf("%s %s: %s\n", s, name, fmt.Sprintf(format, a...))
}

type resp struct {
	code int
	body string
	h    http.Header
	pr   string
	err  error
}

func do(c *http.Client, method, url string, h map[string]string, body io.Reader) resp {
	r, err := http.NewRequest(method, url, body)
	must(err)
	r.Header.Set("CF-Connecting-IP", callerIP)
	for k, v := range h {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	res, err := c.Do(r)
	if err != nil {
		return resp{err: err}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return resp{res.StatusCode, string(b), res.Header, res.Proto, err}
}

func short(err error) string {
	if err == nil {
		return "no error"
	}
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i > 0 && len(s) > 110 {
		s = "…" + s[max(0, len(s)-110):]
	}
	return s
}

func svc(scheme, port, path string) string {
	return scheme + "://ab3xq9" + port + "." + domain + path
}

type echoed struct {
	Method, Proto, Host, URI, Remote string
	TLS                              bool
	Header                           http.Header
}

func check(args []string) {
	dir, what := args[0], args[1]
	e1 := edge{from: edgeIP, cert: "origin-pull", dir: dir}
	e2 := e1
	e2.h2 = true
	c1, c2 := e1.client(), e2.client()
	switch what {
	case "basic":
		basic(dir, e1, c1, c2)
	case "headers":
		headers(c1)
	case "streams":
		streams(e1, c1, c2)
	case "upstreams":
		upstreams(e1, e2, c1, c2)
	case "port80":
		port80(e1, c1)
	case "unavailable": // claudam-control down or answering 5xx
		r := do(c2, "GET", svc("https", "3456", "/echo"), nil, nil)
		ok(r.code == 502 && r.h.Get("X-Claudam-Error") == "route_unavailable" && json.Valid([]byte(r.body)), args[2], "%d %q %s %v", r.code, r.h.Get("X-Claudam-Error"), r.body, r.err)
	case "idle":
		idle(e1, e2)
	case "limits":
		limits(e1)
	}
	fmt.Printf("== %s: %d ok, %d failed\n", what, pass, fail)
	if fail > 0 {
		os.Exit(1)
	}
}

func basic(dir string, e1 edge, c1, c2 *http.Client) {
	r := do(c2, "GET", svc("https", "3456", "/echo?a=1&b=%2F"), nil, nil)
	var e echoed
	json.Unmarshal([]byte(r.body), &e)
	ok(r.code == 200 && e.URI == "/echo?a=1&b=%2F" && r.pr == "HTTP/2.0" && e.Proto == "HTTP/1.1", "service answers", "%d client %s, service saw %s %s from %s %v", r.code, r.pr, e.Proto, e.URI, e.Remote, r.err)
	for name, u := range map[string]string{"port not opened": svc("https", "5000", "/"), "no such group": "https://zzzzzz3456." + domain + "/", "not a service name": "https://www." + domain + "/"} {
		r := do(c1, "GET", u, map[string]string{"Authorization": "Bearer secret"}, nil)
		ok(r.code == 404 && r.h.Get("X-Claudam-Error") == "not_found" && json.Valid([]byte(r.body)), name, "%d %q %s %v", r.code, r.h.Get("X-Claudam-Error"), r.h.Get("Content-Type"), r.err)
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS", "PATCH", "HEAD"} {
		var b io.Reader
		if m == "POST" || m == "PUT" {
			b = strings.NewReader("body")
		}
		r := do(c1, m, svc("https", "3456", "/echo"), nil, b)
		var e echoed
		json.Unmarshal([]byte(r.body), &e)
		ok(r.code == 200 && (e.Method == m || m == "HEAD"), "method "+m, "%d service saw %q", r.code, e.Method)
	}
	for _, code := range []int{201, 204, 301, 304, 401, 403, 404, 500, 502, 503, 504} {
		r := do(c1, "GET", svc("https", "3456", fmt.Sprintf("/status?c=%d", code)), nil, nil)
		if r.code != code || r.h.Get("X-Claudam-Error") != "" {
			ok(false, "service's own status", "%d came back as %d %v %v", code, r.code, r.h, r.err)
		}
	}
	ok(true, "service's own status", "201 to 504 pass through, no X-Claudam-Error")
	for p, why := range map[string]string{"3461": "nobody listens in the VM", "3462": "the gateway drops"} {
		t := time.Now()
		r := do(c1, "GET", svc("https", p, "/"), nil, nil)
		ok(r.code == 502 && r.h.Get("X-Claudam-Error") == "upstream_unreachable" && !strings.Contains(r.body, "10.200"), why, "%d %q after %.1fs %s %v", r.code, r.h.Get("X-Claudam-Error"), time.Since(t).Seconds(), r.body, r.err)
	}
	r = do(c1, "GET", svc("https", "3456", "/die"), nil, nil)
	ok(r.err != nil && r.code == 200, "service dies mid-response", "%d, client gets: %s", r.code, short(r.err))
	// Who may connect to 443.
	for _, x := range []struct{ name, cert, host string }{{"no client certificate", "", "ab3xq93456." + domain}, {"a foreign CA's certificate", "foreign-pull", "ab3xq93456." + domain}} {
		e := edge{from: edgeIP, cert: x.cert, dir: dir}
		r := do(e.client(), "GET", "https://"+x.host+"/echo", nil, nil)
		ok(r.err != nil, "443 with "+x.name, "%s", short(r.err))
	}
	r = do(c1, "GET", svc("https", "3456", "/api/x"), map[string]string{"Host": domain}, nil)
	ok(r.code == 421, "SNI of a service, Host of the web admin", "%d %v", r.code, r.err)
	r = do(c1, "GET", svc("https", "3456", "/echo"), map[string]string{"Host": "ab3xq93459." + domain}, nil)
	ok(r.code == 421, "SNI of one service, Host of another", "%d %v", r.code, r.err)
	for _, sni := range []string{"", "a.b." + domain, "other.example"} {
		conn, err := e1.dial(context.Background(), "tcp", ":443")
		must(err)
		cfg := e1.tls()
		cfg.ServerName, cfg.InsecureSkipVerify = sni, true
		tc := tls.Client(conn, cfg)
		err = tc.Handshake()
		names := ""
		if err == nil {
			names = strings.Join(tc.ConnectionState().PeerCertificates[0].DNSNames, ",")
		}
		conn.Close()
		ok(err != nil, "SNI "+fmt.Sprintf("%q", sni), "%s %s", short(err), names)
	}
}

// headers is V14: credentials reach the service as sent, the platform's
// headers cannot be forged in either direction.
func headers(c *http.Client) {
	sent := map[string]string{"Authorization": "Bearer sk-lab-1", "Cookie": "a=1; b=2", "X-Api-Key": "k-1", "Origin": "https://app.example", "Referer": "https://app.example/x",
		"X-Forwarded-For": "192.0.2.66", "X-Forwarded-Proto": "gopher", "X-Forwarded-Host": "evil.example", "X-Real-Ip": "192.0.2.66",
		"X-Claudam-Upstream": "10.200.1.99:22", "X-Claudam-Proto": "https", "X-Claudam-Service-Host": "zzzzzz3456." + domain, "x-claudam-anything": "1", "Accept-Encoding": "br", "User-Agent": "lab/1"}
	r := do(c, "GET", svc("https", "3456", "/echo"), sent, nil)
	var e echoed
	json.Unmarshal([]byte(r.body), &e)
	for _, k := range []string{"Authorization", "Cookie", "X-Api-Key", "Origin", "Referer", "Accept-Encoding", "User-Agent"} {
		ok(e.Header.Get(k) == sent[k], "to the service: "+k, "%q", e.Header.Get(k))
	}
	ok(len(e.Header["X-Forwarded-For"]) == 1 && e.Header.Get("X-Forwarded-For") == callerIP, "X-Forwarded-For", "%q", e.Header["X-Forwarded-For"])
	ok(e.Header.Get("X-Forwarded-Proto") == "https", "X-Forwarded-Proto", "%q", e.Header.Get("X-Forwarded-Proto"))
	ok(e.Header.Get("X-Forwarded-Host") == "ab3xq93456."+domain, "X-Forwarded-Host", "%q", e.Header.Get("X-Forwarded-Host"))
	ok(e.Host == "ab3xq93456."+domain, "Host", "%q", e.Host)
	left := []string{}
	for k := range e.Header {
		if strings.HasPrefix(k, "X-Claudam-") {
			left = append(left, k)
		}
	}
	ok(len(left) == 0, "X-Claudam-* to the service", "%v", left)
	fmt.Printf("     all headers the service saw: %v\n", e.Header)
	r = do(c, "GET", svc("https", "3456", "/spoof"), nil, nil)
	ok(r.code == 418 && r.h.Get("X-Claudam-Error") == "" && r.h.Get("X-Claudam-Upstream") == "", "X-Claudam-* from the service", "%d %v", r.code, r.h)
	ok(len(r.h["Cloudflare-Cdn-Cache-Control"]) == 1 && r.h.Get("Cloudflare-CDN-Cache-Control") == "no-store", "Cloudflare-CDN-Cache-Control", "%q", r.h["Cloudflare-Cdn-Cache-Control"])
	ok(r.h.Get("Cache-Control") == "public, max-age=60" && r.h.Get("Set-Cookie") != "", "the service's own Cache-Control, Set-Cookie", "%q", r.h.Get("Cache-Control"))
	for _, h := range []string{"Strict-Transport-Security", "Content-Security-Policy", "Server", "Via", "Alt-Svc"} {
		fmt.Printf("     response %s: %q\n", h, r.h[h])
	}
	r = do(c, "OPTIONS", svc("https", "3456", "/echo"), map[string]string{"Origin": "https://app.example", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-api-key"}, nil)
	json.Unmarshal([]byte(r.body), &e)
	ok(e.Method == "OPTIONS" && e.Header.Get("Access-Control-Request-Headers") == "x-api-key", "preflight", "service saw %s", e.Method)
	r = do(c, "GET", svc("https", "5000", "/"), nil, nil)
	ok(r.h.Get("Cloudflare-CDN-Cache-Control") == "no-store", "platform error is not cached", "%q", r.h.Get("Cloudflare-CDN-Cache-Control"))
}

func wsDial(e edge, url string, sub ...string) (*websocket.Conn, *http.Response, error) {
	e.h2 = false
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cl := e.client()
	cl.Timeout = 0
	c, r, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: cl, HTTPHeader: http.Header{"Cf-Connecting-Ip": {callerIP}, "Cookie": {"ws=1"}, "Authorization": {"Bearer ws"}}, Subprotocols: sub})
	if err == nil {
		c.SetReadLimit(16 << 20)
	}
	return c, r, err
}

func wsEcho(name string, e edge, url string) {
	c, r, err := wsDial(e, url, "lab")
	if err != nil {
		code := 0
		x := ""
		if r != nil {
			code, x = r.StatusCode, r.Header.Get("X-Claudam-Error")
		}
		ok(false, name, "dial: %d %s %s", code, x, short(err))
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	big := make([]byte, 4<<20)
	rand.Read(big)
	n := 0
	for i := range 50 {
		msg := []byte(fmt.Sprintf("m%d", i))
		if i == 49 {
			msg = big
		}
		if err := c.Write(ctx, websocket.MessageBinary, msg); err != nil {
			break
		}
		if _, b, err := c.Read(ctx); err == nil && bytes.Equal(b, msg) {
			n++
		}
	}
	c.Write(ctx, websocket.MessageText, []byte("headers"))
	_, b, _ := c.Read(ctx)
	var h http.Header
	json.Unmarshal(b, &h)
	ok(n == 50 && c.Subprotocol() == "lab" && h.Get("Authorization") == "Bearer ws" && h.Get("X-Forwarded-For") == callerIP, name, "%d of 50 echoed (last one 4 MiB), subprotocol %q, Authorization %q, X-Forwarded-For %q", n, c.Subprotocol(), h.Get("Authorization"), h.Get("X-Forwarded-For"))
}

// streams is V3: WebSocket, SSE and large bodies through Caddy and the gateway.
func streams(e1 edge, c1, c2 *http.Client) {
	wsEcho("WebSocket", e1, svc("https", "3456", "/ws"))
	for name, c := range map[string]*http.Client{"SSE over HTTP/1.1": c1, "SSE over HTTP/2": c2} {
		r, _ := http.NewRequest("GET", svc("https", "3456", "/sse?n=20&every=100ms"), nil)
		res, err := c.Do(r)
		if err != nil {
			ok(false, name, "%v", err)
			continue
		}
		var worst time.Duration
		n := 0
		buf := make([]byte, 4096)
		for {
			k, err := res.Body.Read(buf)
			for _, l := range strings.Split(string(buf[:k]), "\n") {
				var i, us int64
				if m, _ := fmt.Sscanf(l, "data: %d %d", &i, &us); m == 2 {
					n++
					worst = max(worst, time.Since(time.UnixMicro(us)))
				}
			}
			if err != nil {
				break
			}
		}
		res.Body.Close()
		ok(n == 20 && worst < 80*time.Millisecond, name, "%d of 20 events, each arrives at most %v after it was sent", n, worst.Round(100*time.Microsecond))
	}
	for name, c := range map[string]*http.Client{"upload over HTTP/1.1": c1, "upload over HTTP/2": c2} {
		const size = 300 << 20
		h := sha256.New()
		t := time.Now()
		r := do(c, "POST", svc("https", "3456", "/upload"), nil, io.TeeReader(io.LimitReader(rand.Reader, size), h))
		want := fmt.Sprintf("%d %s <nil>", size, hex.EncodeToString(h.Sum(nil)))
		ok(r.body == want, name, "300 MiB, sha256 equal: %v, %.1fs %v", r.body == want, time.Since(t).Seconds(), r.err)
	}
	t := time.Now()
	r := do(c2, "GET", svc("https", "3456", "/bytes?n=524288000"), nil, nil)
	ok(len(r.body) == 524288000, "download", "500 MiB in %.1fs %v", time.Since(t).Seconds(), r.err)
	t = time.Now()
	r = do(c1, "GET", svc("https", "3456", "/slow?d=45s"), nil, nil)
	ok(r.code == 200, "45 s before the first byte", "%d after %.0fs", r.code, time.Since(t).Seconds())
}

func grpcConn(e edge, port string) *grpc.ClientConn {
	name := "ab3xq9" + port + "." + domain
	cfg := e.tls()
	cfg.ServerName = name
	cc, err := grpc.NewClient("passthrough:///"+name+":443", grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithAuthority(name),
		grpc.WithContextDialer(func(ctx context.Context, a string) (net.Conn, error) { return e.dial(ctx, "tcp", a) }))
	must(err)
	return cc
}

// upstreams is V10.
func upstreams(e1, e2 edge, c1, c2 *http.Client) {
	cc := grpcConn(e2, "3457")
	defer cc.Close()
	tc := testgrpc.NewTestServiceClient(cc)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	// grpc-go's own interoperability cases; they call log.Fatal on failure.
	interop.DoEmptyUnaryCall(ctx, tc)
	interop.DoLargeUnaryCall(ctx, tc)
	interop.DoClientStreaming(ctx, tc)
	interop.DoServerStreaming(ctx, tc)
	interop.DoPingPong(ctx, tc)
	interop.DoEmptyStream(ctx, tc)
	interop.DoCustomMetadata(ctx, tc)
	interop.DoStatusCodeAndMessage(ctx, tc)
	interop.DoSpecialStatusMessage(ctx, tc)
	interop.DoUnimplementedMethod(ctx, cc)
	interop.DoCancelAfterBegin(ctx, tc)
	interop.DoCancelAfterFirstResponse(ctx, tc)
	interop.DoTimeoutOnSleepingServer(ctx, tc)
	ok(true, "gRPC over h2c", "interop cases: unary, client, server and bidirectional streams, metadata and trailers, status, cancel, deadline")
	for port, want := range map[string]string{"3461": "nobody listens in the VM (declared http)", "5000": "port not opened"} {
		x := grpcConn(e2, port)
		var h metadata.MD
		_, err := testgrpc.NewTestServiceClient(x).EmptyCall(ctx, &testgrpc.Empty{}, grpc.Header(&h))
		x.Close()
		st := status.Convert(err)
		ok(st.Code() == codes.Unavailable || st.Code() == codes.Unimplemented, "gRPC, "+want, "%v %q %v", st.Code(), st.Message(), h.Get("x-claudam-error"))
	}
	for name, c := range map[string]*http.Client{"HTTP/1.1": c1, "HTTP/2": c2} {
		r := do(c, "GET", svc("https", "3460", "/echo"), nil, nil)
		var e echoed
		json.Unmarshal([]byte(r.body), &e)
		ok(r.code == 200 && e.Proto == "HTTP/2.0" && !e.TLS, "h2c upstream, client "+name, "%d service saw %s tls=%v %v", r.code, e.Proto, e.TLS, r.err)
		r = do(c, "GET", svc("https", "3458", "/echo"), nil, nil)
		json.Unmarshal([]byte(r.body), &e)
		ok(r.code == 200 && e.TLS, "https upstream (self-signed), client "+name, "%d service saw %s tls=%v host %s %v", r.code, e.Proto, e.TLS, e.Host, r.err)
	}
	wsEcho("WebSocket on an https upstream", e1, svc("https", "3458", "/ws"))
	wsEcho("WebSocket on an h2c upstream", e1, svc("https", "3460", "/ws"))
	r := do(c1, "GET", svc("https", "3463", "/echo"), nil, nil)
	ok(r.code == 502 && r.h.Get("X-Claudam-Error") == "upstream_unreachable", "h2c chosen for an HTTP/1.1 service", "%d %q %v", r.code, r.h.Get("X-Claudam-Error"), r.err)
}

// port80 is V16.
func port80(e1 edge, c1 *http.Client) {
	r := do(c1, "GET", svc("http", "3456", "/echo?x=1"), nil, nil)
	var e echoed
	json.Unmarshal([]byte(r.body), &e)
	ok(r.code == 200 && e.Header.Get("X-Forwarded-Proto") == "http", "http:// where it is taken", "%d X-Forwarded-Proto %q X-Forwarded-For %q %v", r.code, e.Header.Get("X-Forwarded-Proto"), e.Header["X-Forwarded-For"], r.err)
	wsEcho("ws://", e1, svc("http", "3456", "/ws"))
	for _, path := range []string{"/a/b?x=1&y=%2Fz", "/", "//evil.example/x", "/%2F%2Fevil.example?q"} {
		r := do(c1, "POST", svc("http", "3459", path), nil, strings.NewReader("x"))
		fmt.Printf("     http://…3459%s -> %d %s\n", path, r.code, r.h.Get("Location"))
		ok(r.code == 308 && strings.HasPrefix(r.h.Get("Location"), svc("https", "3459", "/")), "308 for an https-only port", "%s", path)
	}
	r = do(c1, "GET", svc("http", "5000", "/"), nil, nil)
	ok(r.code == 404 && r.h.Get("X-Claudam-Error") == "not_found", "port not opened", "%d %v", r.code, r.err)
	for _, x := range []struct{ name, from, host string }{
		{"apex", edgeIP, domain}, {"address", edgeIP, hostIP}, {"two labels", edgeIP, "a.b." + domain}, {"another domain", edgeIP, "ab3xq93456.other.example"}, {"empty Host", edgeIP, "-"},
		{"a service's name from outside the ranges", otherIP, "ab3xq93456." + domain}, {"an https-only port from outside the ranges", otherIP, "ab3xq93459." + domain}, {"apex from outside the ranges", otherIP, domain}} {
		conn, err := edge{from: x.from}.dial(context.Background(), "tcp", ":80")
		must(err)
		h := "Host: " + x.host + "\r\n"
		if x.host == "-" {
			h = "Host:\r\n"
		}
		fmt.Fprintf(conn, "GET /echo HTTP/1.1\r\n%sCF-Connecting-IP: %s\r\n\r\n", h, callerIP)
		conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		b, err := io.ReadAll(conn)
		conn.Close()
		ok(len(b) == 0 && (err == nil || !errors.Is(err, os.ErrDeadlineExceeded)), "80, "+x.name, "%d bytes came back %q (%v)", len(b), string(b[:min(len(b), 60)]), err)
	}
}
