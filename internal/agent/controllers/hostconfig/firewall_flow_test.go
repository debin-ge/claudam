package hostconfig_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/control/fwconfirm"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The control plane's firewall flow (03 §3.3) against the in-process agent:
// the store bridges straight to the agent's store and action runner, the
// canary probe sees the simulated host firewall, 8006 and 22 are stubs.

const pveFP = "AA:BB"

type bridge struct {
	e *env

	mu     sync.Mutex
	events []string

	pveBad atomic.Int32 // number of PVECert calls still to fail
	fired  atomic.Int32 // rollback timers fired by the test
}

func (b *bridge) GetHost(_ context.Context, name string) (pg.Host, error) {
	return pg.Host{Name: name, Address: "127.0.0.1", SSHPort: 22, PVECertFP: pveFP}, nil
}

func (b *bridge) GetResource(ctx context.Context, _, kind, name string) (pg.Resource, error) {
	r, err := b.e.a.DB.GetResource(ctx, kind, name)
	if err != nil {
		return pg.Resource{}, err
	}
	return pg.Resource{Kind: kind, Name: name, Generation: r.Generation, SpecBytes: r.SpecBytes}, nil
}

func (b *bridge) GetStatus(ctx context.Context, _, kind, name string) (pg.ResourceStatus, error) {
	st, err := b.e.a.DB.GetStatus(ctx, kind, name)
	if err != nil {
		return pg.ResourceStatus{}, pg.ErrNotFound
	}
	return pg.ResourceStatus{Status: st.Body}, nil
}

func (b *bridge) GetAction(ctx context.Context, id string) (pg.Action, json.RawMessage, error) {
	rec, err := b.e.a.Actions.Get(ctx, id)
	if err != nil {
		return pg.Action{}, nil, pg.ErrNotFound
	}
	return pg.Action{ID: id, Kind: rec.Kind, State: rec.Status.State, Reason: rec.Status.Reason}, rec.Status.Result, nil
}

func (b *bridge) InsertAction(ctx context.Context, a pg.Action) error {
	_, _, err := b.e.a.Actions.Submit(ctx, a.Body)
	return err
}

func (b *bridge) AddEvent(_ context.Context, _ *string, _, code, _, _, _ string, _ any) error {
	b.mu.Lock()
	b.events = append(b.events, code)
	b.mu.Unlock()
	return nil
}

func (b *bridge) count(code string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.events {
		if c == code {
			n++
		}
	}
	return n
}

// Probes.

func (b *bridge) Transaction(ctx context.Context, _ pg.Host) (fwconfirm.TxInfo, error) {
	v, err := b.e.c.FW.Transaction(ctx)
	if err != nil || v == nil {
		return fwconfirm.TxInfo{}, errors.New("no open transaction")
	}
	j, _ := json.Marshal(v)
	var tx fwconfirm.TxInfo
	return tx, json.Unmarshal(j, &tx)
}

func (b *bridge) PVECert(context.Context, pg.Host) (string, error) {
	if b.pveBad.Add(-1) >= 0 {
		return "00:00", nil
	}
	return pveFP, nil
}

func (b *bridge) SSH(context.Context, pg.Host) error { return nil }

// Canary: the listener must be open and the simulated rules must let a
// new connection from outside through.
func (b *bridge) Canary(ctx context.Context, h pg.Host, port int) (bool, error) {
	addr := b.e.c.FW.CanaryAddrBound()
	if addr == "" || !b.e.srv.Reachable("vmbr0", port) {
		return false, nil
	}
	return fwconfirm.DialCanary(ctx, addr, node, time.Second)
}

// run drives the agent (reconcile, actions, and the rollback timer of a
// transaction left unconfirmed) until ctx ends.
func (b *bridge) run(ctx context.Context, fireAfterPending bool) {
	for ctx.Err() == nil {
		b.e.a.Actions.RunPending(ctx)
		_, _ = b.e.c.Reconcile(ctx, node)
		if fireAfterPending {
			// The timer "runs out" only for a transaction the flow refused
			// to confirm.
			if v, err := b.e.c.FW.Transaction(ctx); err == nil && v != nil && v.State == resources.FirewallPendingConfirm &&
				int(b.fired.Load()) < b.count(resources.EvCPFirewallVerifyFail) {
				if _, err := b.e.h.Fire("claudam-fw-rollback-" + v.ID + ".timer"); err == nil {
					b.fired.Add(1)
					// No Refresh here: the next reconcile pass must pick
					// the outcome up on its own (04 §9.6).
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newFlow(t *testing.T, fire bool) (*env, *bridge, *fwconfirm.Confirmer, context.CancelFunc) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	b := &bridge{e: e}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.run(ctx, fire) }()
	t.Cleanup(func() { cancel(); <-done })
	c := fwconfirm.New(fwconfirm.Config{Store: b, Probes: b, Poll: 5 * time.Millisecond, Attempts: 2, Wait: 20 * time.Second})
	return e, b, c, cancel
}

func runFlow(t *testing.T, c *fwconfirm.Confirmer) fwconfirm.Outcome {
	t.Helper()
	got := make(chan fwconfirm.Outcome, 1)
	if _, err := c.Start(context.Background(), context.Background(), node, func(o fwconfirm.Outcome) { got <- o }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(context.Background(), context.Background(), node, nil); !errors.Is(err, fwconfirm.ErrBusy) {
		t.Fatalf("second flow: %v", err)
	}
	select {
	case o := <-got:
		return o
	case <-time.After(30 * time.Second):
		t.Fatal("flow did not end")
		return fwconfirm.Outcome{}
	}
}

// Normal path: canary reachable before, not after; Confirmed in one go.
func TestFirewallFlowConfirms(t *testing.T) {
	e, b, c, _ := newFlow(t, false)
	if ok, _ := b.Canary(context.Background(), pg.Host{}, resources.FirewallCanaryPort); !ok {
		t.Fatal("canary not reachable before the first enable")
	}
	o := runFlow(t, c)
	if !o.Confirmed || o.Attempts != 1 {
		t.Fatalf("outcome %+v", o)
	}
	row, _ := e.c.FW.State(context.Background())
	if row.State != resources.FirewallConfirmed {
		t.Fatalf("agent state %s", row.State)
	}
	if ok, _ := b.Canary(context.Background(), pg.Host{}, resources.FirewallCanaryPort); ok {
		t.Fatal("canary still reachable after the enable")
	}
	for _, p := range []int{22, 8006, 9443} {
		if !e.srv.Reachable("vmbr0", p) {
			t.Fatalf("port %d closed", p)
		}
	}
	if b.count(resources.EvCPFirewallVerifyFail) != 0 || b.count(resources.EvCPFirewallGaveUp) != 0 {
		t.Fatal("unexpected events")
	}
}

// 8006 presents the wrong certificate once: not confirmed, the timer
// reverts, the single retry confirms.
func TestFirewallFlowRetriesOnce(t *testing.T) {
	e, b, c, _ := newFlow(t, true)
	b.pveBad.Store(2) // both attempts of the first verification
	o := runFlow(t, c)
	if !o.Confirmed || o.Attempts != 2 {
		t.Fatalf("outcome %+v", o)
	}
	if b.count(resources.EvCPFirewallVerifyFail) != 1 || b.fired.Load() != 1 {
		t.Fatalf("verify-failed events %d, timers fired %d", b.count(resources.EvCPFirewallVerifyFail), b.fired.Load())
	}
	row, _ := e.c.FW.State(context.Background())
	if row.State != resources.FirewallConfirmed {
		t.Fatalf("agent state %s", row.State)
	}
}

// Verification fails both times: reverted twice, gives up with a critical
// event, the host is back where it was (Disabled).
func TestFirewallFlowGivesUp(t *testing.T) {
	e, b, c, _ := newFlow(t, true)
	b.pveBad.Store(100)
	o := runFlow(t, c)
	if o.Confirmed || o.Attempts != 2 || !strings.Contains(o.Reason, "8006") {
		t.Fatalf("outcome %+v", o)
	}
	if b.count(resources.EvCPFirewallGaveUp) != 1 || b.count(resources.EvCPFirewallVerifyFail) != 2 {
		t.Fatal("events")
	}
	row, _ := e.c.FW.State(context.Background())
	if row.State != resources.FirewallDisabled || row.LastTxResult != resources.TxReverted {
		t.Fatalf("agent %+v", row)
	}
}
