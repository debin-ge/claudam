package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/interop"
	testgrpc "google.golang.org/grpc/interop/grpc_testing"
)

// services are what runs inside the work VM. args: the directory of certs,
// the address to listen on.
func services(args []string) {
	dir, addr := args[0], args[1]
	mux := serviceMux()
	h1 := new(http.Protocols)
	h1.SetHTTP1(true)
	h2c := new(http.Protocols)
	h2c.SetUnencryptedHTTP2(true)
	h2c.SetHTTP1(true)
	serve := func(port string, p *http.Protocols) {
		s := &http.Server{Addr: addr + ":" + port, Handler: mux, Protocols: p}
		go func() { log.Fatal(s.ListenAndServe()) }()
	}
	serve("3456", h1)
	serve("3459", h1)
	serve("3460", h2c)
	serve("3463", h1)
	serve("40000", h1)
	serve("7892", h1)
	go func() {
		s := &http.Server{Addr: addr + ":3458", Handler: mux}
		log.Fatal(s.ListenAndServeTLS(dir+"/tenant-self-signed.crt", dir+"/tenant-self-signed.key"))
	}()
	l, err := net.Listen("tcp", addr+":3457")
	must(err)
	g := grpc.NewServer()
	testgrpc.RegisterTestServiceServer(g, interop.NewTestServer())
	log.Fatal(g.Serve(l))
}

func serviceMux() http.Handler {
	mux := http.NewServeMux()
	// What the service sees.
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "proto": r.Proto, "host": r.Host, "uri": r.RequestURI, "remote": r.RemoteAddr, "tls": r.TLS != nil, "header": r.Header})
	})
	// A service that writes the platform's headers itself.
	mux.HandleFunc("/spoof", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Claudam-Error", "not_found")
		w.Header().Set("X-Claudam-Upstream", "192.0.2.1:1")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "max-age=3600")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Set-Cookie", "s=1; Path=/")
		w.WriteHeader(418)
		fmt.Fprint(w, "from the service")
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		c, _ := strconv.Atoi(r.URL.Query().Get("c"))
		w.WriteHeader(c)
		fmt.Fprintf(w, "service says %d", c)
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		every, _ := time.ParseDuration(r.URL.Query().Get("every"))
		w.Header().Set("Content-Type", "text/event-stream")
		fl := http.NewResponseController(w)
		for i := range n {
			fmt.Fprintf(w, "data: %d %d\n\n", i, time.Now().UnixMicro())
			if fl.Flush() != nil {
				return
			}
			select {
			case <-r.Context().Done():
				log.Printf("sse: client gone after %d events", i+1)
				return
			case <-time.After(every):
			}
		}
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		fmt.Fprintf(w, "%d %s %v", n, hex.EncodeToString(h.Sum(nil)), err)
	})
	mux.HandleFunc("/bytes", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		w.Header().Set("Content-Length", strconv.Itoa(n))
		buf := make([]byte, 32<<10)
		for n > 0 {
			k := min(n, len(buf))
			w.Write(buf[:k])
			n -= k
		}
	})
	// Just enough of the Anthropic Messages API for one turn of Claude Code
	// (V6), behind the key a tenant's service would check itself.
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("messages: Authorization %q X-Api-Key %q", r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"))
		if r.Header.Get("Authorization") != "Bearer labkey" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"no key"}}`)
			return
		}
		var q struct {
			Stream bool
			Model  string
		}
		json.NewDecoder(r.Body).Decode(&q)
		if !q.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"pong from the lab"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`, q.Model)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []string{
			fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}}`, q.Model),
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from the lab"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":4}}`,
			`{"type":"message_stop"}`} {
			var k struct{ Type string }
			json.Unmarshal([]byte(e), &k)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", k.Type, e)
			http.NewResponseController(w).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	// Answers after d without having sent anything.
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		d, _ := time.ParseDuration(r.URL.Query().Get("d"))
		time.Sleep(d)
		fmt.Fprint(w, "slow")
	})
	// Dies in the middle of a response.
	mux.HandleFunc("/die", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.Write(make([]byte, 1000))
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"lab"}})
		if err != nil {
			log.Printf("ws accept: %v", err)
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(16 << 20)
		for {
			t, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if string(b) == "headers" {
				b, _ = json.Marshal(r.Header)
			}
			if c.Write(r.Context(), t, b) != nil {
				return
			}
		}
	})
	return mux
}
