package agentclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/pki"
	"claudam/internal/resources"
)

// agent is a TLS server that answers /v1/info with the given apiVersions
// and records the requests it got.
type agent struct {
	mu       sync.Mutex
	versions []string
	puts     []map[string]string // apiVersion and the headers of each PUT
	metrics  http.HandlerFunc    // answers /v1/metrics/... when set
}

func (a *agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.metrics != nil && strings.HasPrefix(r.URL.Path, "/v1/metrics/") {
		a.metrics(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"version": "x", "apiVersions": a.versions})
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		var env struct {
			APIVersion string `json:"apiVersion"`
		}
		_ = json.Unmarshal(b, &env)
		got := map[string]string{"apiVersion": env.APIVersion}
		for _, h := range []string{"Claudam-Controller", "CC-Controller", "Claudam-Spec-Digest", "CC-Spec-Digest", "Claudam-Request-Id", "CC-Request-Id"} {
			got[h] = r.Header.Get(h)
		}
		a.puts = append(a.puts, got)
		_ = json.NewEncoder(w).Encode(PutResult{Generation: 1})
	}
}

func newPair(t *testing.T, versions []string) (*agent, *Client) {
	t.Helper()
	now := time.Now()
	controlCA, err := pki.NewCA("claudam control CA", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	agentCA, err := pki.NewCA("claudam agent CA", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	client, err := pki.IssueLeaf(controlCA, pki.LeafSpec{CommonName: "ctl-test", Usage: pki.ClientAuth, Validity: time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.IssueLeaf(agentCA, pki.LeafSpec{CommonName: "node", IPs: []net.IP{net.ParseIP("127.0.0.1")}, Usage: pki.ServerAuth, Validity: time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	clientPin, _ := pki.PinPEM(client.CertPEM)
	var id pki.ServerIdentity
	if err := id.Set(leaf); err != nil {
		t.Fatal(err)
	}
	cfg, err := pki.ServerConfig(&id, controlCA.CertPEM, func() []string { return []string{clientPin} })
	if err != nil {
		t.Fatal(err)
	}
	a := &agent{versions: versions}
	// Not httptest's TLS: it puts in its own certificate when the config
	// has none, and this one serves through GetCertificate.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: a, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(tls.NewListener(ln, cfg)) }()
	t.Cleanup(func() { _ = srv.Close() })
	pin, _ := pki.PinPEM(leaf.CertPEM)
	c, err := New("https://"+ln.Addr().String(), pin, Identity{ControllerID: "ctl-test", Epoch: func() int64 { return 1 }, Client: client, AgentCA: agentCA.CertPEM}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return a, c
}

func (a *agent) last() map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.puts[len(a.puts)-1]
}

// 08 rule 3.5: until /v1/info lists claudam/v1 the client sends the
// envelope version and release schema every agent takes (cc/v1); the
// headers always go under both names.
func TestLegacyUntilInfo(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		versions []string
		want     string
		schema   string
	}{
		{"old agent", []string{resources.LegacyAPIVersion}, resources.LegacyAPIVersion, resources.LegacyAgentReleaseSchema},
		{"new agent", resources.APIVersions(), resources.APIVersion, resources.AgentReleaseSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, c := newPair(t, tc.versions)
			if _, err := c.PutResource(ctx, "Fake", "f1", "node", 1, []byte(`{}`), "sha256:aa"); err != nil {
				t.Fatal(err)
			}
			if got := a.last()["apiVersion"]; got != resources.LegacyAPIVersion || c.ReleaseSchema() != resources.LegacyAgentReleaseSchema {
				t.Fatalf("before Info: %s %s", got, c.ReleaseSchema())
			}
			if _, err := c.Info(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := c.PutResource(ctx, "Fake", "f1", "node", 2, []byte(`{}`), "sha256:aa"); err != nil {
				t.Fatal(err)
			}
			p := a.last()
			if p["apiVersion"] != tc.want || c.ReleaseSchema() != tc.schema {
				t.Fatalf("after Info: %s %s", p["apiVersion"], c.ReleaseSchema())
			}
			if p["Claudam-Controller"] != "ctl-test;epoch=1" || p["CC-Controller"] != p["Claudam-Controller"] ||
				p["Claudam-Spec-Digest"] != "sha256:aa" || p["CC-Spec-Digest"] != "sha256:aa" ||
				p["Claudam-Request-Id"] == "" || p["CC-Request-Id"] != p["Claudam-Request-Id"] {
				t.Fatalf("headers %v", p)
			}
		})
	}
}

// An agent from before M14-19 has no metrics route: the mux answers a bare
// 404. That is told apart from the agent's own NotFound (03 §4.6).
func TestWorkMetricsUnknownRoute(t *testing.T) {
	ctx := context.Background()
	a, c := newPair(t, resources.APIVersions())
	a.mu.Lock()
	a.metrics = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("range") {
		case "old":
			http.NotFound(w, r)
		case "gone":
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NotFound", "message": "x", "details": map[string]any{"reason": "NoWorkVM"}}})
		default:
			if r.URL.Path != "/v1/metrics/tenants/Zk7mP2/work" {
				t.Errorf("path %s", r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"vmid":11007,"points":[]}`))
		}
	}
	a.mu.Unlock()
	if _, err := c.WorkMetrics(ctx, "Zk7mP2", "old"); !IsUnknownRoute(err) {
		t.Fatalf("old agent: %v", err)
	}
	_, err := c.WorkMetrics(ctx, "Zk7mP2", "gone")
	if IsUnknownRoute(err) || !IsCode(err, resources.CodeNotFound) {
		t.Fatalf("NotFound: %v", err)
	}
	raw, err := c.WorkMetrics(ctx, "Zk7mP2", "1h")
	if err != nil || string(raw) != `{"vmid":11007,"points":[]}` {
		t.Fatalf("%s %v", raw, err)
	}
}
