//go:build weblab

// Command upstream is weblab's stand-in for a tenant (services_test.go):
// `serve` is the services in the work VM behind the gateway's address,
// `get` and `ws` are clients that have to run inside the lab's network, and
// `fail` is a claudam-control that only answers 500; given an upstream it
// leads every name there as a Meridian port and answers 500 when asked about
// the key. What it is asked it writes to /var/lib/claudam-web/asked.
package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	switch os.Args[1] {
	case "serve":
		serve()
	case "fail":
		asked, err := os.Create("/var/lib/claudam-web/asked")
		must(err)
		log.Fatal(http.ListenAndServe(os.Args[2], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(asked).Encode(map[string]any{"uri": r.RequestURI, "header": r.Header})
			if len(os.Args) > 3 && r.URL.Path == "/internal/service-route" {
				w.Header().Set("X-Claudam-Upstream", os.Args[3])
				w.Header().Set("X-Claudam-Proto", "http")
				w.Header().Set("X-Claudam-Auth", "meridian")
				return
			}
			w.Header().Set("X-Internal", "leak")
			http.Error(w, "leak: internal error", http.StatusInternalServerError)
		})))
	case "get":
		get(os.Args[2:])
	default:
		log.Fatalf("unknown command %q", os.Args[1])
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func serve() {
	h1, h2c := new(http.Protocols), new(http.Protocols)
	h1.SetHTTP1(true)
	h2c.SetHTTP1(true)
	h2c.SetUnencryptedHTTP2(true)
	m := mux()
	for port, p := range map[string]*http.Protocols{"3456": h1, "3459": h1, "3460": h2c, "3463": h1, "3464": h1} {
		s := &http.Server{Addr: ":" + port, Handler: m, Protocols: p}
		go func() { log.Fatal(s.ListenAndServe()) }()
	}
	// A service with a certificate of its own making.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	c := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	must(err)
	s := &http.Server{Addr: ":3458", Handler: m, TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	log.Fatal(s.ListenAndServeTLS("", ""))
}

func mux() http.Handler {
	m := http.NewServeMux()
	flush := func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush() }
	// What the service sees.
	echo := func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "proto": r.Proto, "host": r.Host, "uri": r.RequestURI, "tls": r.TLS != nil, "header": r.Header})
	}
	m.HandleFunc("/echo", echo)
	m.HandleFunc("/v1/models", echo)
	m.HandleFunc("/profiles/list", echo)
	// A service that writes the platform's headers itself.
	m.HandleFunc("/spoof", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Claudam-Error", "not_found")
		w.Header().Set("X-Claudam-Upstream", "192.0.2.1:1")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "max-age=3600")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusTeapot)
	})
	// ?n events ?every apart, then silence for ?then before it ends.
	sse := func(w http.ResponseWriter, r *http.Request) {
		var n int
		_, _ = fmt.Sscan(r.FormValue("n"), &n)
		every, _ := time.ParseDuration(r.FormValue("every"))
		then, _ := time.ParseDuration(r.FormValue("then"))
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range n {
			if i > 0 {
				time.Sleep(every)
			}
			fmt.Fprintf(w, "data: %d %d\n\n", i, time.Now().UnixMicro())
			flush(w)
		}
		time.Sleep(then)
	}
	m.HandleFunc("/sse", sse)
	m.HandleFunc("/v1/messages", sse)
	m.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		fmt.Fprintf(w, "%d %s %v", n, hex.EncodeToString(h.Sum(nil)), err)
	})
	// Dies in the middle of a response.
	m.HandleFunc("/die", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write(make([]byte, 1000))
		flush(w)
		panic(http.ErrAbortHandler)
	})
	// A bidirectional gRPC stream as it is on the wire: every message comes
	// back at once, the status is a trailer.
	m.HandleFunc("/lab.Echo/Chat", func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Header.Get("Te") != "trailers" {
			http.Error(w, "not gRPC: "+r.Proto+" TE "+r.Header.Get("Te"), http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		flush(w)
		for {
			var h [5]byte
			if _, err := io.ReadFull(r.Body, h[:]); err != nil {
				if err == io.EOF {
					w.Header().Set("Grpc-Status", "0")
				} else {
					w.Header().Set("Grpc-Status", "13")
					w.Header().Set("Grpc-Message", err.Error())
				}
				return
			}
			b := make([]byte, binary.BigEndian.Uint32(h[1:]))
			_, _ = io.ReadFull(r.Body, b)
			_, _ = w.Write(append(h[:], b...))
			flush(w)
		}
	})
	// The WebSocket handshake; afterwards the bytes come back as they are:
	// nothing on the way looks at the frames.
	m.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.ProtoMajor != 1 {
			http.Error(w, "not a WebSocket: "+r.Proto, http.StatusUpgradeRequired)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))
		_ = rw.Flush()
		_, _ = io.Copy(c, rw)
	})
	return m
}

// get makes one request to -addr and prints what came back as JSON. With
// -ws it asks for a WebSocket and sends a line through it.
func get(args []string) {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	addr := fs.String("addr", "", "address to connect to")
	url := fs.String("url", "", "the request's URL")
	cert := fs.String("cert", "", "client certificate and key, without .crt and .key")
	ws := fs.Bool("ws", false, "")
	must(fs.Parse(args))
	cfg := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the lab's own certificates are checked in the test itself
	if *cert != "" {
		kp, err := tls.LoadX509KeyPair(*cert+".crt", *cert+".key")
		must(err)
		cfg.Certificates = []tls.Certificate{kp}
	}
	req, err := http.NewRequest("GET", *url, nil)
	must(err)
	req.Header.Set("CF-Connecting-IP", "192.0.2.77")
	req.Header.Set("X-Api-Key", "lab-secret")
	req.Header.Set("Authorization", "Bearer lab-secret")
	out := map[string]any{}
	defer func() { must(json.NewEncoder(os.Stdout).Encode(out)) }()
	c, err := net.DialTimeout("tcp", *addr, 5*time.Second)
	if err != nil {
		out["error"] = err.Error()
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	if req.URL.Scheme == "https" {
		cfg.ServerName = req.URL.Hostname()
		c = tls.Client(c, cfg)
	}
	if *ws {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	} else {
		req.Close = true
	}
	must(req.Write(c))
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, req)
	if err != nil {
		out["error"] = err.Error()
		return
	}
	out["code"], out["header"] = res.StatusCode, res.Header
	if *ws && res.StatusCode == http.StatusSwitchingProtocols {
		_, _ = io.WriteString(c, "through\n")
		line, err := br.ReadString('\n')
		out["body"] = line
		if err != nil {
			out["error"] = err.Error()
		}
		return
	}
	b, err := io.ReadAll(res.Body)
	out["body"] = string(b)
	if err != nil {
		out["error"] = err.Error()
	}
}
