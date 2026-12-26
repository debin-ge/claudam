package app

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A body that trickles in is given up, whether or not the handler reads
// it; one that arrived leaves the handler all its time, and the connection
// its next request.
func TestLimitBodies(t *testing.T) {
	const limit = 300 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("POST /read", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "too slow", http.StatusBadRequest)
			return
		}
		select {
		case <-time.After(3 * limit):
			_, _ = io.WriteString(w, "done")
		case <-r.Context().Done():
			t.Error("the handler's context ended after the body arrived")
		}
	})
	mux.HandleFunc("POST /refuse", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusForbidden) })
	srv := httptest.NewUnstartedServer(limitBodies(mux, limit))
	srv.Config.ReadHeaderTimeout = 10 * time.Second
	srv.Start()
	defer srv.Close()

	dial := func() (net.Conn, *bufio.Reader) {
		t.Helper()
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		return c, bufio.NewReader(c)
	}
	for path, want := range map[string]int{"/read": http.StatusBadRequest, "/refuse": http.StatusForbidden} {
		c, r := dial()
		start := time.Now()
		if _, err := fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{", path); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_, err = r.ReadByte()
		if res.StatusCode != want || err == nil || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %d after %v, then %v; want %d and the connection closed", path, res.StatusCode, time.Since(start), err, want)
		}
		_ = c.Close()
	}

	c, r := dial()
	defer func() { _ = c.Close() }()
	for range 2 {
		if _, err := fmt.Fprintf(c, "POST /read HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || strings.TrimSpace(string(b)) != "done" {
			t.Fatalf("%d %s", res.StatusCode, b)
		}
	}
}
