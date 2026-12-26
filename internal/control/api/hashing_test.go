package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"claudam/internal/control/credential"
)

// TestLoginHashingGate is 06 M14 "密码计算的并发": of 20 logins at once at
// most 2 compute and 8 wait; the others answer 503 with Retry-After, are
// not counted as failures and are audited as busy. The login works
// afterwards.
func TestLoginHashingGate(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()

	// The comparisons stand still until every login that will be refused
	// has its answer.
	release := make(chan struct{})
	var mu sync.Mutex
	running, peak := 0, 0
	x.s.hashHook = func() {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		<-release
		mu.Lock()
		running--
		mu.Unlock()
	}
	const refused = 20 - credential.GateRunning - credential.GateWaiting
	answers := make(chan resp, 20)
	for i := range 20 {
		go func() {
			// A source each, so that the rate limit per source stays out.
			req, _ := http.NewRequest("POST", x.srv.URL+"/api/v1/session", strings.NewReader(loginBody("wrong-password", "000000")))
			req.Host = publicHost
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
			res, err := x.srv.Client().Do(req)
			if err != nil {
				t.Error(err)
				answers <- resp{}
				return
			}
			defer res.Body.Close()
			var body map[string]any
			_ = json.NewDecoder(res.Body).Decode(&body)
			answers <- resp{code: res.StatusCode, hdr: res.Header, body: body}
		}()
	}
	for range refused {
		r := <-answers
		if r.code != http.StatusServiceUnavailable || r.errCode() != "Unavailable" || r.hdr.Get("Retry-After") != "5" {
			t.Fatalf("a login over the limit: %d %v Retry-After %q", r.code, r.body, r.hdr.Get("Retry-After"))
		}
	}
	close(release)
	for range 20 - refused {
		if r := <-answers; r.code != http.StatusUnauthorized {
			t.Fatalf("a login that was computed: %d %v", r.code, r.body)
		}
	}
	mu.Lock()
	if peak != credential.GateRunning {
		t.Errorf("%d computations at once", peak)
	}
	mu.Unlock()
	if n := x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/session' AND request_summary->>'result' = 'busy' AND result_status = 503`); n != refused {
		t.Errorf("%d busy audit rows, want %d", n, refused)
	}
	x.s.limits.mu.Lock()
	failed := len(x.s.limits.recent)
	x.s.limits.mu.Unlock()
	if failed != 20-refused {
		t.Errorf("%d failures counted, want %d", failed, 20-refused)
	}
	x.loginOK("operate")
}
