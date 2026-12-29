package proxies

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"claudam/internal/guest/gwapi"
	"claudam/internal/socks5"
	fake "claudam/test/socks5"
)

func TestOperatorChecks(t *testing.T) {
	pw := rand.Text()
	server, err := fake.Start("user", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	exit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trace":
			fmt.Fprintln(w, "ip=1.2.3.4")
		case "/checkip":
			fmt.Fprintln(w, "1.2.3.4")
		case "/other":
			fmt.Fprintln(w, "1.2.3.5")
		case "/redirect":
			http.Redirect(w, r, "/checkip", http.StatusFound)
		default:
			fmt.Fprintln(w, "127.0.0.1")
		}
	}))
	defer exit.Close()
	client := socks5.New(server.Addr(), "user", pw, time.Second)
	targets := [2]string{exit.URL + "/trace", exit.URL + "/checkip"}
	if c := probe(t.Context(), client, false, targets); !c.OK || c.Targets != nil {
		t.Errorf("connection: %+v", c)
	}
	if c := probe(t.Context(), client, true, targets); !c.OK || c.EgressIP != "1.2.3.4" || len(c.Targets) != 2 {
		t.Errorf("quality: %+v", c)
	}
	for _, path := range []string{"/other", "/private", "/redirect"} {
		targets[1] = exit.URL + path
		c := probe(t.Context(), client, true, targets)
		if c.OK || c.EgressIP != "" || c.Reason != gwapi.VerdictInconclusive || len(c.Targets) != 2 || (c.Targets[1].EgressIP != "") != (path == "/other") {
			t.Errorf("%s: %+v", path, c)
		}
	}
	wrong := socks5.New(server.Addr(), "user", rand.Text(), time.Second)
	if c := probe(t.Context(), wrong, true, targets); c.OK || c.Reason != gwapi.VerdictProxyAuthFailed || c.Targets != nil {
		t.Errorf("auth: %+v", c)
	}
	server.Mute.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if c := probe(ctx, client, false, targets); c.OK || c.Reason == "" {
		t.Errorf("timeout: %+v", c)
	}
	server.Close()
	if c := probe(t.Context(), client, false, targets); c.OK || c.Reason != gwapi.VerdictProxyUnreachable {
		t.Errorf("offline: %+v", c)
	}
}
