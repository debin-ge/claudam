// Package m3 holds the M3 acceptance tests that need claudam-control and an
// agent process: the host configuration API and host actions (03 §4.3).
// The HostConfig controller itself and the firewall flow are tested
// in-process against test/fakehost (internal/agent/controllers/hostconfig),
// because the test build of the agent binary does not run host commands.
package m3

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/harness"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func controlEnv(t *testing.T) (*harness.Env, *harness.Control) {
	t.Helper()
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	return e, c
}

const cfgPath = "/api/v1/hosts/" + harness.Node + "/config"

func errCode(t *testing.T, b []byte) string {
	t.Helper()
	var v struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &v)
	return v.Error.Code
}

// waitAgentGeneration waits until the agent holds HostConfig at gen.
func waitAgentGeneration(t *testing.T, e *harness.Env, gen int64) json.RawMessage {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, b, _ := e.Do("GET", "/v1/resources/HostConfig/"+harness.Node, nil, nil)
		if st == 200 {
			var v struct {
				Metadata struct {
					Generation int64 `json:"generation"`
				} `json:"metadata"`
				Spec json.RawMessage `json:"spec"`
			}
			harness.MustJSON(t, b, &v)
			if v.Metadata.Generation == gen {
				return v.Spec
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("agent never got HostConfig generation %d", gen)
	return nil
}

func TestPatchHostConfig(t *testing.T) {
	e, c := controlEnv(t)
	waitAgentGeneration(t, e, 1)

	// A mutable change, with sets given unsorted: normalized, next
	// generation, delivered; no firewall change.
	st, b := c.API("PATCH", cfgPath, map[string]any{"kernel": map[string]any{"smt": "On"}, "pools": []string{"claudam-work", "claudam-gw", "claudam-tpl", "extra"}}, nil)
	if st != 200 {
		t.Fatalf("patch: %d %s", st, b)
	}
	var out struct {
		Generation          int64           `json:"generation"`
		Spec                json.RawMessage `json:"spec"`
		FirewallApplyNeeded bool            `json:"firewallApplyNeeded"`
	}
	harness.MustJSON(t, b, &out)
	if out.Generation != 2 || out.FirewallApplyNeeded {
		t.Fatalf("patch result %s", b)
	}
	spec := waitAgentGeneration(t, e, 2)
	if !strings.Contains(string(spec), `"smt":"On"`) || !strings.Contains(string(spec), `"pools":["claudam-gw","claudam-tpl","claudam-work","extra"]`) {
		t.Fatalf("agent spec %s", spec)
	}

	// The same patch again: no new generation.
	if st, b := c.API("PATCH", cfgPath, map[string]any{"kernel": map[string]any{"smt": "On"}}, nil); st != 200 || !strings.Contains(string(b), `"generation":2`) {
		t.Fatalf("idempotent patch: %d %s", st, b)
	}

	// Adding a firewall rule needs firewall-apply.
	rules := []map[string]any{{"iface": "vmbr0", "proto": "icmp", "icmpType": "echo-request", "comment": "ping"},
		{"iface": "vmbr0", "proto": "tcp", "dport": 2222, "comment": "extra"}}
	st, b = c.API("PATCH", cfgPath, map[string]any{"firewall": map[string]any{"extraRules": rules}}, nil)
	if st != 200 || !strings.Contains(string(b), `"firewallApplyNeeded":true`) {
		t.Fatalf("firewall patch: %d %s", st, b)
	}

	// Refused: an immutable field, an unknown field, a rule touching 22.
	for _, tc := range []struct {
		patch any
		code  string
	}{
		{map[string]any{"sdn": map[string]any{"vnets": map[string]any{"gwout": map[string]any{"isolatePorts": false}}}}, resources.CodeImmutableFieldChanged},
		// Only the two naming families' zones exist (08 rule 3.5); the
		// family is switched by migrate-objects, not by a patch.
		{map[string]any{"sdn": map[string]any{"zone": "other"}}, resources.CodeSchemaInvalidValue},
		{map[string]any{"sdn": map[string]any{"zone": "cczone"}}, resources.CodeSchemaInvalidValue},
		{map[string]any{"ssh": map[string]any{"passwordAuthentication": true}}, resources.CodeImmutableFieldChanged},
		{map[string]any{"kernel": map[string]any{"bogus": true}}, resources.CodeSchemaUnknownField},
		{map[string]any{"firewall": map[string]any{"extraRules": []map[string]any{{"iface": "vmbr0", "proto": "tcp", "dport": 22, "comment": "x"}}}}, ""},
	} {
		st, b := c.API("PATCH", cfgPath, tc.patch, nil)
		if st < 400 || st >= 500 || (tc.code != "" && errCode(t, b) != tc.code) {
			t.Fatalf("patch %v: %d %s", tc.patch, st, b)
		}
	}
	r, err := c.DB.GetResource(context.Background(), harness.Node, resources.KindHostConfig, harness.Node)
	if err != nil || r.Generation != 3 {
		t.Fatalf("generation after refused patches: %d %v", r.Generation, err)
	}
}

func TestHostActions(t *testing.T) {
	e, c := controlEnv(t)
	waitAgentGeneration(t, e, 1)
	act := func(path string, body any) string {
		t.Helper()
		st, b := c.API("POST", "/api/v1/hosts/"+harness.Node+"/actions/"+path, body, nil)
		if st != 202 {
			t.Fatalf("%s: %d %s", path, st, b)
		}
		var v struct {
			ActionID string `json:"actionId"`
		}
		harness.MustJSON(t, b, &v)
		return v.ActionID
	}
	wait := func(id string) string {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			a, _, err := c.DB.GetAction(context.Background(), id)
			if err == nil {
				switch a.State {
				case resources.ActionSucceeded, resources.ActionFailed, resources.ActionRejected, resources.ActionExpired:
					return a.State
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("action %s did not finish", id)
		return ""
	}
	if s := wait(act("pause", map[string]any{"durationSeconds": 600, "note": "test"})); s != resources.ActionSucceeded {
		t.Fatalf("pause: %s", s)
	}
	if s := wait(act("resume", nil)); s != resources.ActionSucceeded {
		t.Fatalf("resume: %s", s)
	}
	if s := wait(act("run-checks", nil)); s != resources.ActionSucceeded {
		t.Fatalf("run-checks: %s", s)
	}
	if s := wait(act("retry", map[string]any{"scope": "Flapping"})); s != resources.ActionSucceeded {
		t.Fatalf("retry: %s", s)
	}
	if s := wait(act("allow-bulk-delete", map[string]any{"count": 2, "validSeconds": 600, "confirm": harness.Node})); s != resources.ActionSucceeded {
		t.Fatalf("allow-bulk-delete: %s", s)
	}
	// Reboot and UpgradePackages carry the boot id the agent reported.
	// (The test build of the agent has no HostConfig controller, so it
	// refuses them; the handlers are tested in-process.)
	for _, path := range []string{"reboot", "upgrade-packages"} {
		id := act(path, map[string]any{"confirm": harness.Node})
		a, _, err := c.DB.GetAction(context.Background(), id)
		if err != nil || !strings.Contains(strings.ReplaceAll(string(a.Body), " ", ""), `"bootId":"boot-1"`) {
			t.Fatalf("%s body %s (%v)", path, a.Body, err)
		}
		wait(id)
	}
	for _, tc := range []struct {
		path string
		body any
	}{
		{"reboot", map[string]any{}},
		{"reboot", map[string]any{"confirm": "other"}},
		{"upgrade-packages", map[string]any{"confirm": harness.Node, "force": true}},
		{"allow-bulk-delete", map[string]any{"count": 0, "validSeconds": 600, "confirm": harness.Node}},
		{"allow-bulk-delete", map[string]any{"count": 1, "validSeconds": 600}},
		{"retry", map[string]any{"scope": "Everything"}},
		{"pause", map[string]any{"durationSeconds": 0}},
		{"pause", map[string]any{"durationSeconds": 60, "extra": 1}},
	} {
		if st, b := c.API("POST", "/api/v1/hosts/"+harness.Node+"/actions/"+tc.path, tc.body, nil); st != 400 {
			t.Fatalf("%s %v: %d %s", tc.path, tc.body, st, b)
		}
	}
	if st, _ := c.API("POST", "/api/v1/hosts/nope/actions/run-checks", nil, nil); st != 404 {
		t.Fatalf("unknown host: %d", st)
	}
}

// Enrollment declares nothing; the first PATCH (even {}) starts from the
// initial values of 02 §2.3.
func TestFirstPatchStartsFromInitialValues(t *testing.T) {
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	st, b := c.API("PATCH", cfgPath, map[string]any{"kernel": map[string]any{"smt": "On"}}, nil)
	if st != 200 {
		t.Fatalf("first patch: %d %s", st, b)
	}
	var out struct {
		Generation          int64                    `json:"generation"`
		Spec                resources.HostConfigSpec `json:"spec"`
		FirewallApplyNeeded bool                     `json:"firewallApplyNeeded"`
	}
	harness.MustJSON(t, b, &out)
	h, err := c.DB.GetHost(context.Background(), harness.Node)
	if err != nil {
		t.Fatal(err)
	}
	want := resources.InitialHostConfig(h.Name, h.HostNumber, h.WANBridge, h.Address)
	want.Kernel.SMT = "On"
	wb, _ := resources.Canonicalize(want)
	gb, _ := resources.Canonicalize(out.Spec)
	if out.Generation != 1 || string(wb) != string(gb) || !out.FirewallApplyNeeded {
		t.Fatalf("first patch result %s", b)
	}
}

// 02 §2.1: the first version may keep SSH password login open (R3); it
// can be closed later and never reopened.
func TestFirstPatchMayKeepPasswordLogin(t *testing.T) {
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	pw := func(v bool) map[string]any { return map[string]any{"ssh": map[string]any{"passwordAuthentication": v}} }
	if st, b := c.API("PATCH", cfgPath, pw(true), nil); st != 200 || !strings.Contains(string(b), `"passwordAuthentication":true`) {
		t.Fatalf("first patch: %d %s", st, b)
	}
	if st, b := c.API("PATCH", cfgPath, pw(false), nil); st != 200 || !strings.Contains(string(b), `"generation":2`) {
		t.Fatalf("closing: %d %s", st, b)
	}
	if st, b := c.API("PATCH", cfgPath, pw(true), nil); st != 422 || errCode(t, b) != resources.CodeImmutableFieldChanged {
		t.Fatalf("reopening: %d %s", st, b)
	}
}
