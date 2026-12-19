// throwaway prototype to measure footprint of a Go cc-agent skeleton
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"time"

	proxmox "github.com/luthermonson/go-proxmox"
	_ "modernc.org/sqlite"
)

func main() {
	caPEM, _ := os.ReadFile("ca.pem")
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	cert, err := tls.LoadX509KeyPair("agent.pem", "agent.key")
	if err != nil {
		log.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:agent.db?_pragma=journal_mode(WAL)")
	if err != nil {
		log.Fatal(err)
	}
	db.Exec(`create table if not exists events(id integer primary key, ts text, code text, detail text)`)

	// PVE client (not called; we only want the code linked in, plus one constructor)
	pve := proxmox.NewClient("https://127.0.0.1:8006/api2/json", proxmox.WithAPIToken("ccagent@pve!agent", "x"))
	_ = pve

	// periodic "check"
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		for range t.C {
			out, _ := exec.Command("cat", "/proc/loadavg").Output()
			db.Exec(`insert into events(ts,code,detail) values(?,?,?)`, time.Now().Format(time.RFC3339Nano), "check", string(out))
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", func(w http.ResponseWriter, r *http.Request) {
		var n int
		db.QueryRow(`select count(*) from events`).Scan(&n)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "events": n, "heap_mb": float64(m.HeapAlloc) / 1e6, "client": r.TLS.PeerCertificates[0].Subject.CommonName})
	})
	mux.HandleFunc("/v1/events", func(w http.ResponseWriter, r *http.Request) {
		rows, _ := db.Query(`select id, ts, code, detail from events order by id desc limit 200`)
		defer rows.Close()
		var out []map[string]any
		for rows.Next() {
			var id int
			var ts, code, detail string
			rows.Scan(&id, &ts, &code, &detail)
			out = append(out, map[string]any{"id": id, "ts": ts, "code": code, "detail": detail})
		}
		json.NewEncoder(w).Encode(out)
	})
	srv := &http.Server{
		Addr:    "127.0.0.1:19443",
		Handler: mux,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    pool,
			Certificates: []tls.Certificate{cert},
		},
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Println("listening")
	_ = context.Background
	log.Fatal(srv.ListenAndServeTLS("", ""))
}
