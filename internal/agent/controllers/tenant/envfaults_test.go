package tenant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

// Environment faults (06 §4.3, 10 M6-08) as the Tenant controller meets
// them.

// failStreaks reads the failure streak of every step.
func (e *env) failStreaks() map[string]int {
	e.t.Helper()
	out := map[string]int{}
	if err := e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		st, err := tx.ListSteps(resources.KindTenant, id)
		for k, v := range st {
			out[k] = v.FailStreak
		}
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// passes runs n reconcile passes; errors are expected while the fault
// lasts, a panic is not.
func (e *env) passes(n int) (errs int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := e.reconcile(); err != nil {
			errs++
		}
		e.srv.WaitIdle(time.Second)
	}
	return errs
}

// waitGlobalHold lets the global backoff elapse, as time would.
func (e *env) waitGlobalHold() {
	e.t.Helper()
	d, err := e.a.Engine.GlobalHold()
	if err == nil {
		return
	}
	if d > resources.GlobalBackoffMax {
		e.t.Fatalf("global hold %s", d)
	}
	time.Sleep(d)
}

func (e *env) noStreaks() {
	e.t.Helper()
	for step, n := range e.failStreaks() {
		if n != 0 {
			e.t.Fatalf("step %s failure streak %d: %s", step, n, e.statusJSON())
		}
	}
}

// globalFault runs a provisioning that meets a host-wide fault: from the
// first hit of the fault point at on (from the start when at is ""). While
// it lasts no step counts a failure; once it is gone the same tenant is
// provisioned with exactly its own VMs.
func globalFault(t *testing.T, at string, set func(e *env, on bool)) {
	e := newEnv(t)
	var hit atomic.Bool
	if at == "" {
		set(e, true)
		hit.Store(true)
	} else {
		restore := faults.Set(func(p string) {
			if p == at && !hit.Swap(true) {
				set(e, true)
			}
		})
		defer restore()
	}
	e.declare()
	e.passes(40)
	if !hit.Load() {
		t.Fatalf("the fault never showed (hit %v): %s", hit.Load(), e.statusJSON())
	}
	if e.status().Phase == resources.TenantReady {
		t.Fatal("ready during the fault")
	}
	e.noStreaks()
	set(e, false)
	e.waitGlobalHold()
	e.converge(80)
	e.wantPhase(resources.TenantReady)
	e.noStreaks()
	if vms := e.tenantVMs(); !slices.Equal(vms, []int{e.spec.Work.VMID, e.spec.Gateway.VMID}) {
		t.Fatalf("tenant VMs %v", vms)
	}
}

// The local PVE API is unreachable (06 §4.3: for 10 minutes; here for
// 40 passes): step failure counts do not move.
func TestEnvPVEUnreachable(t *testing.T) {
	globalFault(t, "tenant.work.clone:pre", func(e *env, on bool) { e.srv.SetUnreachable(on) })
}

// /etc/pve turns read-only (no quorum): a host-wide condition, not a
// failure of the tenant's steps.
func TestEnvConfigFSReadOnly(t *testing.T) {
	globalFault(t, "tenant.work.clone:pre", func(e *env, on bool) { e.srv.SetReadOnlyFS(on) })
}

// The tenant's storage is offline when it is admitted: admission cannot
// read it, which is host-wide. (What PVE does to a clone into a storage
// that goes offline mid-way is not verified, 07 §2; the clone's task
// failure counts like any other task failure.)
func TestEnvStorageOffline(t *testing.T) {
	globalFault(t, "", func(e *env, on bool) { e.srv.SetStorageActive(e.spec.Storage, !on) })
}

// While PVE is unreachable a Ready tenant's health is not turned into
// corrections: nothing is written, and it is Ready again afterwards.
func TestEnvPVEUnreachableWhenReady(t *testing.T) {
	e := ready(t)
	before := len(pveWrites(e))
	e.srv.SetUnreachable(true)
	e.passes(10)
	e.c.PatrolOnce(context.Background())
	e.srv.SetUnreachable(false)
	e.waitGlobalHold()
	e.converge(20)
	e.wantPhase(resources.TenantReady)
	if w := pveWrites(e); len(w) != before {
		t.Fatalf("writes during the outage: %v", w[before:])
	}
	if n := e.events(resources.EvTenantGatewayRecreated) + e.events(resources.EvTenantGatewayRestarted); n != 0 {
		t.Fatalf("%d corrections", n)
	}
}

// The Guest Agent of a Ready tenant's gateway stops answering: `claudam-gw
// status` times out, GatewayHealthy reports GuestAgentTimeout, nothing is
// restarted or rebuilt, and it recovers by itself.
func TestEnvGuestAgentHang(t *testing.T) {
	e := ready(t)
	e.c.G.Timeout = func(string) time.Duration { return 50 * time.Millisecond }
	handle := e.srv.Guest
	e.srv.Guest = func(vmid int, cmd []string, in []byte) fakepve.GuestResult {
		if vmid == e.spec.Gateway.VMID {
			return fakepve.GuestResult{Hang: true}
		}
		return handle(vmid, cmd, in)
	}
	before := len(pveWrites(e))
	e.c.PatrolOnce(context.Background())
	e.pass()
	e.wantCond(resources.CondGatewayHealthy, resources.CondFalse, "GuestAgentTimeout")
	e.wantCond(resources.CondGatewayRunning, resources.CondTrue, "")
	if w := pveWrites(e); len(w) != before {
		t.Fatalf("corrections while the Guest Agent hangs: %v", w[before:])
	}
	e.srv.Guest = handle
	e.c.PatrolOnce(context.Background())
	e.pass()
	e.wantCond(resources.CondGatewayHealthy, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
}

// A hanging Guest Agent during provisioning ends the step's call at its
// hard timeout; the pass returns instead of waiting forever.
func TestEnvGuestAgentHangDuringProvisioning(t *testing.T) {
	e := newEnv(t)
	e.c.G.Timeout = func(string) time.Duration { return 50 * time.Millisecond }
	handle := e.srv.Guest
	e.srv.Guest = func(vmid int, cmd []string, in []byte) fakepve.GuestResult {
		return fakepve.GuestResult{Hang: true}
	}
	e.declare()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 30; i++ {
			_, _ = e.reconcile()
			e.srv.WaitIdle(time.Second)
		}
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("passes did not return")
	}
	if e.status().Phase == resources.TenantReady {
		t.Fatal("ready without a Guest Agent")
	}
	if c := e.cond(resources.CondGatewayConfigured); c.Status == resources.CondTrue {
		t.Fatalf("GatewayConfigured %+v", c)
	}
	e.srv.Guest = handle
	_ = e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTenant, id)
	})
	e.converge(80)
	e.wantPhase(resources.TenantReady)
}

// The agent's disk is full (06 §4.3): a new declaration is refused with an
// internal error (the control plane retries it later), nothing is half
// stored, passes over existing tenants do not panic, and once there is
// room the same declaration is accepted.
func TestEnvAgentStoreFull(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	e.secret("proxy-"+other, 1, "u2", "p2")
	b, _ := json.Marshal(map[string]any{"type": resources.SecretPasswordHash, "data": map[string]string{"hash": "$6$o$otherhashotherhash"}})
	if _, err := e.a.PutSecret(ctx, "workpw-"+other, 1, b); err != nil {
		t.Fatal(err)
	}
	db := e.a.DB.SQL()
	var pages int64
	if err := db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	// Fill the last free space, then cap the file at its size.
	if _, err := db.Exec(`CREATE TABLE filler (b BLOB)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages+2)); err != nil {
		t.Fatal(err)
	}
	full := false
	for i := 0; i < 10000 && !full; i++ {
		if _, err := db.Exec(`INSERT INTO filler (b) VALUES (randomblob(512))`); err != nil {
			full = strings.Contains(err.Error(), "full")
			if !full {
				t.Fatal(err)
			}
		}
	}
	if !full {
		t.Fatal("the store never filled up")
	}
	env := fixture.Envelope(resources.KindTenant, other, 1, otherSpec())
	_, err := e.a.PutResource(ctx, resources.KindTenant, other, resources.Digest(env.Spec), fixture.EnvelopeBytes(env))
	if err == nil {
		t.Fatal("declaration accepted on a full store")
	}
	if _, ok := resources.AsError(err); ok {
		t.Fatalf("a full store is not the declaration's fault: %v", err)
	}
	if _, err := e.a.DB.GetStatus(ctx, resources.KindTenant, other); err == nil {
		t.Fatal("half stored")
	}
	_ = e.a.DB.View(ctx, func(tx *sqlite.Tx) error {
		if _, err := tx.GetResource(resources.KindTenant, other); err == nil {
			t.Fatal("resource stored")
		}
		return nil
	})
	e.passes(3)
	e.c.PatrolOnce(ctx)

	// Room again.
	if _, err := db.Exec(`DROP TABLE filler`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA max_page_count = 1073741823`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.PutResource(ctx, resources.KindTenant, other, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		t.Fatal(err)
	}
	e.converge(20)
	e.wantPhase(resources.TenantReady)
}
