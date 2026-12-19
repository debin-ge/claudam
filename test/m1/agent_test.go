//go:build fakeresource

// Package m1 holds the M1 acceptance tests that run a real claudam-agent process
// (test build) against the simulated PVE (06 §2 M1).
package m1

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
	"claudam/test/harness"
)

const fake = "Fake"

var ours = []int{301, 302, 303}

func fakeSpec(label string) harness.FakeSpec {
	return harness.FakeSpec{State: resources.StatePresent, VMIDs: ours, Label: label}
}

// foreign places "someone else's" VM next to ours.
func foreign(e *harness.Env) {
	e.PVE.AddVM(fakepve.VM{VMID: 900, Name: "someone-else", Status: "running", Config: map[string]string{"description": "not ours", "memory": "512"}})
}

func checkFinal(t *testing.T, e *harness.Env, label string) {
	t.Helper()
	ids := e.PVE.VMIDs()
	want := []int{301, 302, 303, 900}
	if !slices.Equal(ids, want) {
		t.Fatalf("VMs on PVE = %v, want %v (no duplicates, nothing missing)", ids, want)
	}
	for i, id := range ours {
		vm, _ := e.PVE.GetVM(id)
		if vm.Lock != "" {
			t.Errorf("VM %d still locked (%s)", id, vm.Lock)
		}
		wantDesc := fmt.Sprintf("claudam:fake=f1;step=%d", i)
		if i == 2 && label != "" {
			wantDesc += ";label=" + label
		}
		if vm.Config["description"] != wantDesc {
			t.Errorf("VM %d description %q, want %q", id, vm.Config["description"], wantDesc)
		}
	}
	vm, _ := e.PVE.GetVM(900)
	if vm.Config["description"] != "not ours" || vm.Status != "running" {
		t.Errorf("foreign VM touched: %+v", vm)
	}
}

// noPendingIntents opens the stopped agent's store and checks for
// leftover Pending intents.
func noPendingIntents(t *testing.T, e *harness.Env) {
	t.Helper()
	e.Stop()
	db, err := sqlite.Open(e.Paths.DB(), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM intents WHERE state = ?`, sqlite.IntentPending).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d Pending intents left", n)
	}
	if err := db.SQL().QueryRow(`SELECT COUNT(*) FROM pve_tasks WHERE state = ?`, sqlite.TaskRunning).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d tasks still recorded as running", n)
	}
}

func TestFakeConvergesEndToEnd(t *testing.T) {
	e := harness.New(t)
	foreign(e)
	e.Start()
	e.SeedHost()
	e.MustPut(fake, "f1", 1, fakeSpec(""))
	s := e.WaitPhase(fake, "f1", "Ready", 1, 20*time.Second)
	for _, c := range s.Conditions {
		if c.Status != resources.CondTrue || c.ObservedGeneration != 1 || c.InputsDigest == "" {
			t.Errorf("condition %+v", c)
		}
	}
	checkFinal(t, e, "")

	// Update the label: only step C is redone.
	e.MustPut(fake, "f1", 2, fakeSpec("blue"))
	s = e.WaitPhase(fake, "f1", "Ready", 2, 20*time.Second)
	checkFinal(t, e, "blue")
	for _, c := range s.Conditions {
		if c.ObservedGeneration != 2 {
			t.Errorf("condition %s at generation %d", c.Type, c.ObservedGeneration)
		}
	}

	// Manifest and info.
	st, b, h := e.Do("GET", "/v1/manifest", nil, nil)
	if st != 200 {
		t.Fatalf("manifest %d %s", st, b)
	}
	var m struct {
		StoreID   string `json:"storeId"`
		Resources []struct {
			Kind, Name, Phase string
			Generation        int64
		} `json:"resources"`
	}
	harness.MustJSON(t, b, &m)
	if m.StoreID == "" || m.StoreID != harness.StoreID(h) || len(m.Resources) != 2 {
		t.Fatalf("manifest %s", b)
	}
	info := e.Info()
	if info["node"] != harness.Node || info["storeId"] != m.StoreID {
		t.Fatalf("info %v", info)
	}

	// Delete: Absent → Deleted → tombstone.
	gone := fakeSpec("blue")
	gone.State = resources.StateAbsent
	e.MustPut(fake, "f1", 3, gone)
	e.WaitPhase(fake, "f1", "Deleted", 3, 20*time.Second)
	if ids := e.PVE.VMIDs(); !slices.Equal(ids, []int{900}) {
		t.Fatalf("after delete VMs = %v", ids)
	}
	if st, b, _ := e.Do("DELETE", "/v1/resources/Fake/f1", nil, nil); st != 200 {
		t.Fatalf("delete %d %s", st, b)
	}
	if st, b := e.Put(fake, "f1", 4, fakeSpec("")); st != 409 || harness.ErrorCode(b) != resources.CodeTombstoned {
		t.Fatalf("put after tombstone: %d %s", st, b)
	}
	noPendingIntents(t, e)
}

func TestAdoptionRules(t *testing.T) {
	e := harness.New(t)
	e.Start()
	e.SeedHost()
	e.MustPut(fake, "f1", 2, fakeSpec("a"))

	// Same generation, same spec: accepted false.
	st, b := e.Put(fake, "f1", 2, fakeSpec("a"))
	var r struct {
		Accepted bool `json:"accepted"`
	}
	harness.MustJSON(t, b, &r)
	if st != 200 || r.Accepted {
		t.Fatalf("duplicate: %d %s", st, b)
	}
	// Same generation, different digest.
	if st, b := e.Put(fake, "f1", 2, fakeSpec("b")); st != 409 || harness.ErrorCode(b) != resources.CodeGenerationConflict {
		t.Fatalf("conflict: %d %s", st, b)
	}
	// Older generation.
	if st, b := e.Put(fake, "f1", 1, fakeSpec("a")); st != 409 || harness.ErrorCode(b) != resources.CodeStaleGeneration {
		t.Fatalf("stale: %d %s", st, b)
	}
	// Immutable field.
	sp := fakeSpec("a")
	sp.VMIDs = []int{401, 402, 403}
	if st, b := e.Put(fake, "f1", 3, sp); st != 422 || harness.ErrorCode(b) != resources.CodeImmutableFieldChanged {
		t.Fatalf("immutable: %d %s", st, b)
	}
	// Digest header mismatch.
	st, b, _ = e.Do("PUT", "/v1/resources/Fake/f2", []byte(`{"apiVersion":"claudam/v1","kind":"Fake","metadata":{"name":"f2","host":"pve01","generation":1},"spec":{"label":"","state":"Present","vmids":[1001,1002,1003]}}`),
		map[string]string{"Claudam-Spec-Digest": "sha256:00"})
	if st != 400 {
		t.Fatalf("digest mismatch: %d %s", st, b)
	}
	// Unknown field.
	body := []byte(`{"apiVersion":"claudam/v1","kind":"Fake","metadata":{"name":"f2","host":"pve01","generation":1},"spec":{"bogus":1,"label":"","state":"Present","vmids":[1001,1002,1003]}}`)
	spec := []byte(`{"bogus":1,"label":"","state":"Present","vmids":[1001,1002,1003]}`)
	st, b, _ = e.Do("PUT", "/v1/resources/Fake/f2", body, map[string]string{"Claudam-Spec-Digest": resources.Digest(spec)})
	if st != 400 || harness.ErrorCode(b) != resources.CodeSchemaUnknownField {
		t.Fatalf("unknown field: %d %s", st, b)
	}
	// Wrong host.
	body = []byte(`{"apiVersion":"claudam/v1","kind":"Fake","metadata":{"name":"f3","host":"other","generation":1},"spec":{"label":"","state":"Present","vmids":[1001,1002,1003]}}`)
	spec = []byte(`{"label":"","state":"Present","vmids":[1001,1002,1003]}`)
	st, b, _ = e.Do("PUT", "/v1/resources/Fake/f3", body, map[string]string{"Claudam-Spec-Digest": resources.Digest(spec)})
	if st != 403 || harness.ErrorCode(b) != resources.CodeWrongHost {
		t.Fatalf("wrong host: %d %s", st, b)
	}
	// A rejected declaration is an event.
	_, b, _ = e.Do("GET", "/v1/events?after=0", nil, nil)
	if !strings.Contains(string(b), resources.EvResourceRejected) {
		t.Fatalf("no RESOURCE_REJECTED event: %s", b)
	}
	// Deleting a resource that has not finished deleting.
	if st, b, _ := e.Do("DELETE", "/v1/resources/Fake/f1", nil, nil); st != 409 {
		t.Fatalf("early delete: %d %s", st, b)
	}
}

// 08 rule 3.5: a control plane from before the rename sends cc/v1 and the
// CC- headers; the agent takes them and answers under both header names.
func TestLegacyProtocol(t *testing.T) {
	e := harness.New(t)
	e.Start()
	e.SeedHost()
	body := []byte(`{"apiVersion":"cc/v1","kind":"Fake","metadata":{"name":"f2","host":"pve01","generation":1},"spec":{"label":"","state":"Present","vmids":[1001,1002,1003]}}`)
	spec := []byte(`{"label":"","state":"Present","vmids":[1001,1002,1003]}`)
	hdr := map[string]string{"Claudam-Controller": "", "CC-Controller": fmt.Sprintf("%s;epoch=%d", harness.ControllerID, e.Epoch),
		"CC-Spec-Digest": resources.Digest(spec), "CC-Request-Id": "req-old"}
	st, b, h := e.Do("PUT", "/v1/resources/Fake/f2", body, hdr)
	if st != 200 {
		t.Fatalf("cc/v1 put: %d %s", st, b)
	}
	for _, n := range []string{"Claudam-Request-Id", "CC-Request-Id"} {
		if h.Get(n) != "req-old" {
			t.Fatalf("%s = %q", n, h.Get(n))
		}
	}
	if h.Get("CC-Store") == "" || h.Get("CC-Store") != h.Get("Claudam-Store") {
		t.Fatalf("store headers %q %q", h.Get("CC-Store"), h.Get("Claudam-Store"))
	}
	// The old digest header is checked like the new one.
	hdr["CC-Spec-Digest"] = "sha256:00"
	if st, b, _ := e.Do("PUT", "/v1/resources/Fake/f3", body, hdr); st != 400 {
		t.Fatalf("digest mismatch: %d %s", st, b)
	}
	// Info lists both versions; the control plane picks the new names from it.
	_, b, _ = e.Do("GET", "/v1/info", nil, nil)
	var info struct {
		APIVersions []string `json:"apiVersions"`
	}
	harness.MustJSON(t, b, &info)
	if !slices.Equal(info.APIVersions, resources.APIVersions()) || !slices.Contains(info.APIVersions, "cc/v1") {
		t.Fatalf("apiVersions %v", info.APIVersions)
	}
	// Another apiVersion is refused.
	other := []byte(strings.Replace(string(body), "cc/v1", "xx/v1", 1))
	if st, b, _ := e.Do("PUT", "/v1/resources/Fake/f4", other, map[string]string{"Claudam-Spec-Digest": resources.Digest(spec)}); st != 400 {
		t.Fatalf("other apiVersion: %d %s", st, b)
	}
}

func TestControllerEpoch(t *testing.T) {
	e := harness.New(t)
	e.Epoch = 3
	e.Start()
	// Reads with the registered id and a low epoch are fine; writes with a
	// lower epoch than seen are refused.
	e.Epoch = 1
	e.SeedHost() // epoch 1 == registered 1: allowed
	if st, b := e.Put(fake, "f1", 1, fakeSpec("")); st != 200 {
		t.Fatalf("put: %d %s", st, b)
	}
	// Take over with epoch 2.
	st, b, _ := e.Do("POST", "/v1/controller/takeover", map[string]any{"controllerId": harness.ControllerID, "epoch": 2, "reason": "test"}, nil)
	if st != 200 || !strings.Contains(string(b), `"resources"`) {
		t.Fatalf("takeover: %d %s", st, b)
	}
	// Old epoch can no longer write.
	if st, b := e.Put(fake, "f1", 2, fakeSpec("x")); st != 403 || harness.ErrorCode(b) != resources.CodeStaleController {
		t.Fatalf("stale epoch write: %d %s", st, b)
	}
	// But can still read.
	if st, _, _ := e.Do("GET", "/v1/manifest", nil, nil); st != 200 {
		t.Fatalf("read with old epoch: %d", st)
	}
	e.Epoch = 2
	if st, b := e.Put(fake, "f1", 2, fakeSpec("x")); st != 200 {
		t.Fatalf("new epoch write: %d %s", st, b)
	}
	// Unknown controller id.
	st, b, _ = e.DoWith(e.ClientFor(e.PKI.Client), "ctl-other", 9, "GET", "/v1/manifest", nil, nil)
	if st != 403 || harness.ErrorCode(b) != resources.CodeUnknownController {
		t.Fatalf("unknown controller: %d %s", st, b)
	}
	// Lower takeover epoch refused.
	st, b, _ = e.Do("POST", "/v1/controller/takeover", map[string]any{"controllerId": harness.ControllerID, "epoch": 1, "reason": "x"}, nil)
	if st != 403 {
		t.Fatalf("lower takeover: %d %s", st, b)
	}

	// Refused writes are events, once per controller id and epoch; refused
	// reads are not (02 §8).
	e.Epoch = 1
	for i := 0; i < 3; i++ {
		if st, _ := e.Put(fake, "f1", 3, fakeSpec("y")); st != 403 {
			t.Fatalf("stale write %d: %d", i, st)
		}
	}
	for i := 0; i < 2; i++ {
		if st, _, _ := e.DoWith(e.ClientFor(e.PKI.Client), "ctl-other", 9, "PUT", "/v1/resources/Fake/f1", []byte(`{}`), nil); st != 403 {
			t.Fatalf("unknown controller write %d: %d", i, st)
		}
	}
	e.Epoch = 2
	_, b, _ = e.Do("GET", "/v1/events?after=0", nil, nil)
	var evs struct {
		Events []struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &evs); err != nil {
		t.Fatalf("events: %v %s", err, b)
	}
	count := map[string]int{}
	for _, ev := range evs.Events {
		count[ev.Code]++
		if ev.Code == resources.EvControllerUnknownRejected && ev.Details["controllerId"] != "ctl-other" {
			t.Fatalf("unknown-controller event details: %v", ev.Details)
		}
	}
	// The stale epoch-1 write above, the three here, the takeover with
	// epoch 1: one id and epoch, so one event. The unknown id: one event;
	// its read was not recorded.
	if count[resources.EvControllerStaleRejected] != 1 || count[resources.EvControllerUnknownRejected] != 1 {
		t.Fatalf("rejection events %v", count)
	}
}

func TestCertificates(t *testing.T) {
	e := harness.New(t)
	e.Start()
	now := time.Now()
	// Client cert from another CA.
	otherCA, _ := pki.NewCA("other", time.Hour, now)
	bad, _ := pki.IssueLeaf(otherCA, pki.LeafSpec{CommonName: "x", Usage: pki.ClientAuth, Validity: time.Hour}, now)
	if st, b, _ := e.DoWith(e.ClientFor(bad), harness.ControllerID, 1, "GET", "/v1/info", nil, nil); st != 0 {
		t.Fatalf("other CA accepted: %d %s", st, b)
	}
	// Right CA, pin not registered.
	unpinned, _ := pki.IssueLeaf(e.PKI.ControlCA, pki.LeafSpec{CommonName: "y", Usage: pki.ClientAuth, Validity: time.Hour}, now)
	if st, b, _ := e.DoWith(e.ClientFor(unpinned), harness.ControllerID, 1, "GET", "/v1/info", nil, nil); st != 0 {
		t.Fatalf("unpinned client accepted: %d %s", st, b)
	}
	// Rotate pins: add the new one (must include current), switch, drop old.
	newPin, _ := pki.PinPEM(unpinned.CertPEM)
	if st, b, _ := e.Do("PUT", "/v1/pki/controller-pins", map[string]any{"pins": []string{newPin}}, nil); st != 400 {
		t.Fatalf("pins without current: %d %s", st, b)
	}
	if st, b, _ := e.Do("PUT", "/v1/pki/controller-pins", map[string]any{"pins": []string{e.PKI.ClientPin, newPin}}, nil); st != 200 {
		t.Fatalf("pins: %d %s", st, b)
	}
	if st, b, _ := e.DoWith(e.ClientFor(unpinned), harness.ControllerID, 1, "GET", "/v1/info", nil, nil); st != 200 {
		t.Fatalf("new pin rejected: %d %s", st, b)
	}

	// Agent certificate renewal: CSR → sign with agent CA → install.
	st, b, _ := e.Do("POST", "/v1/pki/csr", nil, nil)
	if st != 200 {
		t.Fatalf("csr: %d %s", st, b)
	}
	var csr struct {
		CSR string `json:"csr"`
	}
	harness.MustJSON(t, b, &csr)
	// A certificate from the wrong CA is refused.
	wrong, _ := pki.SignCSR(otherCA, []byte(csr.CSR), pki.LeafSpec{CommonName: harness.Node, Usage: pki.ServerAuth, Validity: time.Hour}, now)
	if st, b, _ := e.Do("PUT", "/v1/pki/certificate", map[string]any{"certificate": string(wrong)}, nil); st != 400 {
		t.Fatalf("wrong-CA cert: %d %s", st, b)
	}
	good, err := pki.SignCSR(e.PKI.AgentCA, []byte(csr.CSR), pki.LeafSpec{CommonName: harness.Node, Usage: pki.ServerAuth, Validity: 2 * time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	if st, b, _ := e.Do("PUT", "/v1/pki/certificate", map[string]any{"certificate": string(good)}, nil); st != 200 {
		t.Fatalf("install cert: %d %s", st, b)
	}
	// New connections now present the new certificate: a client pinned to
	// the old one fails, one pinned to the new one works.
	if st, _, _ := e.Do("GET", "/v1/info", nil, nil); st != 0 {
		t.Fatalf("old agent pin still accepted after renewal")
	}
	e.PKI.Agent = pki.KeyPair{CertPEM: good}
	e.RefreshClient()
	c := e.ClientFor(e.PKI.Client)
	if st, b, _ := e.DoWith(c, harness.ControllerID, 1, "GET", "/v1/info", nil, nil); st != 200 {
		t.Fatalf("new agent pin: %d %s", st, b)
	}
	// Survives a restart.
	e.Stop()
	e.Start()
}

func TestActionsOnceAndPreconditions(t *testing.T) {
	e := harness.New(t)
	e.Start()
	e.SeedHost()
	e.MustPut(fake, "f1", 1, fakeSpec(""))
	e.WaitPhase(fake, "f1", "Ready", 1, 20*time.Second)

	id := ulid.Make().String()
	body := harness.ActionBody(id, resources.ActionRunChecks, resources.KindHostConfig, harness.Node, 300, nil, nil)
	if st, b, _ := e.Do("POST", "/v1/actions", body, nil); st != 202 {
		t.Fatalf("submit: %d %s", st, b)
	}
	st, b, _ := e.Do("POST", "/v1/actions", body, nil)
	if st != 200 {
		t.Fatalf("resubmit: %d %s", st, b)
	}
	rec := e.WaitAction(id, 20*time.Second)
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("RunChecks: %+v", rec)
	}
	// lastAction is published on the target's status.
	_, s, _ := e.Resource(resources.KindHostConfig, harness.Node)
	if s.LastAction == nil || s.LastAction.ID != id || s.LastAction.State != resources.ActionSucceeded {
		t.Fatalf("lastAction %+v", s.LastAction)
	}

	// Retry with a stale generation precondition is Rejected (200).
	rid := ulid.Make().String()
	st, b, _ = e.Do("POST", "/v1/actions", harness.ActionBody(rid, resources.ActionRetry, fake, "f1", 300,
		map[string]any{"generation": 7}, map[string]any{"scope": "Steps"}), nil)
	var rr resources.ActionRecord
	harness.MustJSON(t, b, &rr)
	if st != 200 || rr.Status.State != resources.ActionRejected {
		t.Fatalf("stale retry: %d %s", st, b)
	}
	// Unsupported target kind.
	if st, b, _ := e.Do("POST", "/v1/actions", harness.ActionBody(ulid.Make().String(), resources.ActionPause, fake, "f1", 300, nil,
		map[string]any{"durationSeconds": 60}), nil); st != 422 {
		t.Fatalf("pause on fake: %d %s", st, b)
	}

	// Pause → mutations stop; Resume → continue.
	pid := ulid.Make().String()
	if st, b, _ := e.Do("POST", "/v1/actions", harness.ActionBody(pid, resources.ActionPause, resources.KindHostConfig, harness.Node, 300, nil,
		map[string]any{"durationSeconds": 600, "note": "test"}), nil); st != 202 {
		t.Fatalf("pause: %d %s", st, b)
	}
	e.WaitAction(pid, 10*time.Second)
	if _, err := os.Stat(e.Paths.Pause()); err != nil {
		t.Fatalf("pause file: %v", err)
	}
	e.MustPut(fake, "f2", 1, harness.FakeSpec{State: resources.StatePresent, VMIDs: []int{311, 312, 313}})
	time.Sleep(1500 * time.Millisecond)
	if _, ok := e.PVE.GetVM(311); ok {
		t.Fatal("VM created while paused")
	}
	vid := ulid.Make().String()
	if st, b, _ := e.Do("POST", "/v1/actions", harness.ActionBody(vid, resources.ActionResume, resources.KindHostConfig, harness.Node, 300, nil, nil), nil); st != 202 {
		t.Fatalf("resume: %d %s", st, b)
	}
	e.WaitAction(vid, 10*time.Second)
	e.WaitPhase(fake, "f2", "Ready", 1, 20*time.Second)
}

func TestActionAcceptedThenCrashExpires(t *testing.T) {
	e := harness.New(t)
	e.Start()
	e.SeedHost()
	e.Stop()
	e.Start("CLAUDAM_FAULT_POINT=action:accepted")
	e.WaitReady(15 * time.Second)
	id := ulid.Make().String()
	st, b, _ := e.Do("POST", "/v1/actions", harness.ActionBody(id, resources.ActionRunChecks, resources.KindHostConfig, harness.Node, 300, nil, nil), nil)
	if st != 0 && st != 202 {
		t.Fatalf("submit: %d %s", st, b)
	}
	e.WaitCrash(10 * time.Second)
	e.Start()
	rec := e.WaitAction(id, 10*time.Second)
	if rec.Status.State != resources.ActionExpired {
		t.Fatalf("after restart: %+v", rec)
	}
}

func TestActionRunningThenCrashNotRepeated(t *testing.T) {
	e := harness.New(t)
	e.Start()
	e.SeedHost()
	e.Stop()
	e.Start("CLAUDAM_FAULT_POINT=action:running")
	e.WaitReady(15 * time.Second)
	id := ulid.Make().String()
	e.Do("POST", "/v1/actions", harness.ActionBody(id, resources.ActionRunChecks, resources.KindHostConfig, harness.Node, 300, nil, nil), nil)
	e.WaitCrash(10 * time.Second)
	e.Start()
	rec := e.WaitAction(id, 10*time.Second)
	if rec.Status.State != resources.ActionFailed {
		t.Fatalf("after restart: %+v", rec)
	}
}

// TestCrashInjection kills the agent at every fault point the fake resource
// passes through and checks the four criteria of 06 §4.1.
func TestCrashInjection(t *testing.T) {
	points := []string{
		"accept:pre-commit", "accept:post-commit", "status:pre-commit",
		"fake.create:pre", "fake.create:sent", "fake.create:tracked", "fake.create:done",
	}
	for _, p := range points {
		hits := []int{1, 2}
		if strings.HasPrefix(p, "accept:") {
			hits = []int{1} // one declaration, one adoption
		}
		for _, hit := range hits {
			t.Run(fmt.Sprintf("%s#%d", p, hit), func(t *testing.T) {
				t.Parallel()
				e := harness.New(t)
				foreign(e)
				e.Start()
				e.SeedHost()
				e.Stop()
				e.Start("CLAUDAM_FAULT_POINT="+p, fmt.Sprintf("CLAUDAM_FAULT_HIT=%d", hit))
				e.WaitReady(15 * time.Second)
				if st, b := e.Put(fake, "f1", 1, fakeSpec("")); st != 0 && st != 200 {
					t.Fatalf("put: %d %s", st, b)
				}
				e.WaitCrash(20 * time.Second)
				e.Start()
				// The control plane resends after a failed request.
				for {
					st, b := e.Put(fake, "f1", 1, fakeSpec(""))
					if st == http.StatusOK {
						break
					}
					t.Fatalf("resend: %d %s", st, b)
				}
				e.WaitPhase(fake, "f1", "Ready", 1, 30*time.Second)
				if !e.PVE.WaitIdle(5 * time.Second) {
					t.Fatal("PVE tasks still running")
				}
				checkFinal(t, e, "")
				noPendingIntents(t, e)
			})
		}
	}
}

func TestDeleteCrashInjection(t *testing.T) {
	for _, p := range []string{"fake.destroy:pre", "fake.destroy:sent", "fake.destroy:tracked", "fake.destroy:done"} {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			e := harness.New(t)
			foreign(e)
			e.Start()
			e.SeedHost()
			e.MustPut(fake, "f1", 1, fakeSpec(""))
			e.WaitPhase(fake, "f1", "Ready", 1, 20*time.Second)
			e.Stop()
			e.Start("CLAUDAM_FAULT_POINT=" + p)
			e.WaitReady(15 * time.Second)
			gone := fakeSpec("")
			gone.State = resources.StateAbsent
			e.Put(fake, "f1", 2, gone)
			e.WaitCrash(20 * time.Second)
			e.Start()
			e.WaitPhase(fake, "f1", "Deleted", 2, 30*time.Second)
			if ids := e.PVE.VMIDs(); !slices.Equal(ids, []int{900}) {
				t.Fatalf("VMs = %v", ids)
			}
			noPendingIntents(t, e)
		})
	}
}

func TestSecrets(t *testing.T) {
	e := harness.New(t)
	e.Start()
	body := map[string]any{"type": "ProxyCredentials", "data": map[string]any{"username": "u1", "password": "p-secret-1"}}
	st, b, _ := e.Do("PUT", "/v1/secrets/proxy-aB3xQ9/1", body, nil)
	if st != 200 || !strings.Contains(string(b), `"stored":true`) {
		t.Fatalf("put: %d %s", st, b)
	}
	st, b, _ = e.Do("PUT", "/v1/secrets/proxy-aB3xQ9/1", body, nil)
	if st != 200 || !strings.Contains(string(b), `"stored":false`) {
		t.Fatalf("repeat: %d %s", st, b)
	}
	body2 := map[string]any{"type": "ProxyCredentials", "data": map[string]any{"username": "u1", "password": "other"}}
	if st, b, _ := e.Do("PUT", "/v1/secrets/proxy-aB3xQ9/1", body2, nil); st != 409 || harness.ErrorCode(b) != resources.CodeSecretVersionConflict {
		t.Fatalf("conflict: %d %s", st, b)
	}
	st, b, _ = e.Do("GET", "/v1/secrets", nil, nil)
	if st != 200 || strings.Contains(string(b), "p-secret-1") {
		t.Fatalf("list: %d %s", st, b)
	}
	if strings.Contains(e.Logs(), "p-secret-1") {
		t.Fatal("secret in logs")
	}
	raw, _ := os.ReadFile(e.Paths.DB())
	if strings.Contains(string(raw), "p-secret-1") {
		t.Fatal("secret stored in clear")
	}
	if st, b, _ := e.Do("DELETE", "/v1/secrets/proxy-aB3xQ9/1", nil, nil); st != 200 {
		t.Fatalf("delete: %d %s", st, b)
	}
}

func TestSecretCrashBeforeCommit(t *testing.T) {
	e := harness.New(t)
	e.Start("CLAUDAM_FAULT_POINT=secret:pre-commit")
	e.WaitReady(15 * time.Second)
	body := map[string]any{"type": "PasswordHash", "data": map[string]any{"hash": "$6$abc$def"}}
	st, _, _ := e.Do("PUT", "/v1/secrets/workpw-aB3xQ9/1", body, nil)
	if st == 200 {
		t.Fatal("success returned although the agent crashed before commit")
	}
	e.WaitCrash(10 * time.Second)
	e.Start()
	st, b, _ := e.Do("GET", "/v1/secrets", nil, nil)
	if st != 200 || strings.Contains(string(b), "workpw") {
		t.Fatalf("secret visible after crash before commit: %s", b)
	}
	if st, b, _ := e.Do("PUT", "/v1/secrets/workpw-aB3xQ9/1", body, nil); st != 200 {
		t.Fatalf("resend: %d %s", st, b)
	}
}

func TestStatusLongPollAndStoreRebuild(t *testing.T) {
	e := harness.New(t)
	foreign(e)
	e.Start()
	e.SeedHost()
	_, _, h := e.Do("GET", "/v1/info", nil, nil)
	store := harness.StoreID(h)

	// Long poll from 0 returns everything; then waits.
	st, b, _ := e.Do("GET", "/v1/status/changes?store="+store+"&since=0&wait=0", nil, nil)
	var ch struct {
		Seq   int64 `json:"seq"`
		Items []struct {
			Kind      string `json:"kind"`
			StatusSeq int64  `json:"statusSeq"`
		} `json:"items"`
	}
	harness.MustJSON(t, b, &ch)
	if st != 200 || len(ch.Items) != 1 {
		t.Fatalf("changes: %d %s", st, b)
	}
	cursor := ch.Seq
	done := make(chan []byte, 1)
	go func() {
		_, b, _ := e.Do("GET", fmt.Sprintf("/v1/status/changes?store=%s&since=%d&wait=30", store, cursor), nil, nil)
		done <- b
	}()
	time.Sleep(200 * time.Millisecond)
	e.MustPut(fake, "f1", 1, fakeSpec(""))
	select {
	case b := <-done:
		if !strings.Contains(string(b), `"Fake"`) {
			t.Fatalf("long poll woke without the change: %s", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("long poll did not wake")
	}
	e.WaitPhase(fake, "f1", "Ready", 1, 20*time.Second)

	// Wrong store id.
	if st, b, _ := e.Do("GET", "/v1/status/changes?store=st-other&since=0&wait=0", nil, nil); st != 409 || harness.ErrorCode(b) != resources.CodeStoreChanged {
		t.Fatalf("store mismatch: %d %s", st, b)
	}

	// Remove the store: a new store id; the agent waits for the reseed and
	// then claims the existing VMs instead of recreating them.
	e.Stop()
	for _, s := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(e.Paths.DB() + s)
	}
	e.Start()
	_, _, h = e.Do("GET", "/v1/info", nil, nil)
	if harness.StoreID(h) == store {
		t.Fatal("store id unchanged after rebuild")
	}
	_, b, _ = e.Do("GET", "/v1/events?after=0", nil, nil)
	if !strings.Contains(string(b), resources.EvAgentStoreCreated) {
		t.Fatalf("no AGENT_STORE_CREATED: %s", b)
	}
	// Reseed in order: HostConfig, then the rest.
	e.SeedHost()
	e.MustPut(fake, "f1", 1, fakeSpec(""))
	e.WaitPhase(fake, "f1", "Ready", 1, 20*time.Second)
	checkFinal(t, e, "")
	_ = json.Valid
}
