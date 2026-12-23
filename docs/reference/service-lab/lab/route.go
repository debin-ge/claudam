package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// port is one opened port of the group ab3xq9; plain is 02's plainHttp.
type port struct {
	proto string
	plain bool
}

const gateway = "10.200.1.17"

var ports = map[string]port{
	"3456":  {"http", true},
	"3457":  {"h2c", true},   // native gRPC server
	"3458":  {"https", true}, // the service's own self-signed certificate
	"3459":  {"http", false},
	"3460":  {"h2c", true},  // HTTP over h2c, with a WebSocket path
	"3461":  {"http", true}, // open on the gateway, nobody listens in the VM
	"3462":  {"http", true}, // not opened on the gateway (it drops)
	"3463":  {"h2c", true},  // the service speaks HTTP/1.1 only: wrong choice
	"3470":  {"http", true}, // Meridian (V6)
	"7892":  {"http", true}, // the gateway's own entry port, asked for as a service
	"40000": {"http", true}, // in the ephemeral range (V4)
}

var nameRe = regexp.MustCompile(`^([a-hj-km-np-z2-9]{6})([1-9][0-9]{3,4})\.` + regexp.QuoteMeta(domain) + `$`)

// route plays claudam-control: GET /internal/service-route as 03 section
// 4.11 writes it, and the web admin's /api. Every route question's headers
// go to the log file, so the checks can see what reached it. POST /lab/mode
// switches it to answering 503 or 500.
func route(args []string) {
	f, err := os.OpenFile(args[0], os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(err)
	var mu sync.Mutex
	var mode atomic.Value
	mode.Store("ok")
	var n atomic.Int64
	quiet := len(args) > 1 && args[1] == "quiet"
	mux := http.NewServeMux()
	notFound := func(w http.ResponseWriter) {
		w.Header().Set("X-Claudam-Error", "not_found")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		fmt.Fprint(w, `{"error":{"type":"claudam","code":"not_found","message":"No service at this address."}}`)
	}
	mux.HandleFunc("GET /internal/service-route", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if !quiet {
			b, _ := json.Marshal(map[string]any{"host": r.Host, "uri": r.RequestURI, "header": r.Header, "method": r.Method, "length": r.ContentLength})
			mu.Lock()
			f.Write(append(b, '\n'))
			mu.Unlock()
		}
		switch mode.Load() {
		case "503":
			w.WriteHeader(503)
			return
		case "500":
			http.Error(w, "internal detail that must not leak", 500)
			return
		}
		host := strings.ToLower(r.Header.Get("X-Claudam-Service-Host"))
		if i := strings.LastIndexByte(host, ':'); i >= 0 {
			host = host[:i]
		}
		m := nameRe.FindStringSubmatch(host)
		if m == nil || m[1] != "ab3xq9" {
			notFound(w)
			return
		}
		p, ok := ports[m[2]]
		if !ok {
			notFound(w)
			return
		}
		switch r.Header.Get("X-Claudam-Service-Scheme") {
		case "https":
		case "http":
			if !p.plain {
				uri := r.Header.Get("X-Forwarded-Uri")
				if !strings.HasPrefix(uri, "/") || strings.HasPrefix(uri, "//") {
					uri = "/"
				}
				w.Header().Set("Location", "https://"+m[1]+m[2]+"."+domain+uri)
				w.WriteHeader(308)
				return
			}
		default:
			notFound(w)
			return
		}
		w.Header().Set("X-Claudam-Upstream", gateway+":"+m[2])
		w.Header().Set("X-Claudam-Proto", p.proto)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "admin api") })
	mux.HandleFunc("POST /lab/mode", func(w http.ResponseWriter, r *http.Request) { mode.Store(r.URL.Query().Get("m")) })
	mux.HandleFunc("GET /lab/count", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, n.Load()) })
	log.Fatal(http.ListenAndServe("127.0.0.1:7080", mux))
}
