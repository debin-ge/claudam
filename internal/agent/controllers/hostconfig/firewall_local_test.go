package hostconfig_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/fwconfirm"
	"claudam/internal/resources"
)

// localStore is the bridge with the details of CP_FIREWALL_CONFIRMED_LOCALLY
// kept.
type localStore struct {
	*bridge
	mu      sync.Mutex
	level   string
	details map[string]any
}

func (l *localStore) AddEvent(ctx context.Context, host *string, level, code, kind, name, msg string, details any) error {
	if code == resources.EvCPFirewallConfirmedLocally {
		l.mu.Lock()
		l.level, l.details = level, details.(map[string]any)
		l.mu.Unlock()
	}
	return l.bridge.AddEvent(ctx, host, level, code, kind, name, msg, details)
}

// With CLAUDAM_EXTERNAL_CHECKS=off the flow runs as before and the
// confirmation is recorded as local; with it on nothing changes (03 §3.3,
// 06 M12 "外部确认的开关").
func TestFirewallFlowConfirmedLocally(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(map[bool]string{false: "on", true: "off"}[local], func(t *testing.T) {
			e := newEnv(t)
			e.put()
			e.converge(20)
			b := &bridge{e: e}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); b.run(ctx, false) }()
			t.Cleanup(func() { cancel(); <-done })
			l := &localStore{bridge: b}
			c := fwconfirm.New(fwconfirm.Config{Store: l, Probes: b, Poll: 5 * time.Millisecond, Attempts: 2, Wait: 20 * time.Second, Local: local})
			want := map[bool]string{false: fwconfirm.ConfirmedExternal, true: fwconfirm.ConfirmedLocal}[local]
			if c.ConfirmedBy() != want {
				t.Fatalf("confirmedBy %q", c.ConfirmedBy())
			}
			o := runFlow(t, c)
			if !o.Confirmed || o.Attempts != 1 {
				t.Fatalf("outcome %+v", o)
			}
			row, _ := e.c.FW.State(context.Background())
			if row.State != resources.FirewallConfirmed {
				t.Fatalf("agent state %s", row.State)
			}
			n := b.count(resources.EvCPFirewallConfirmedLocally)
			if !local {
				if n != 0 {
					t.Fatalf("%d local confirmations with the checks on", n)
				}
				return
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			if n != 1 || l.level != resources.LevelWarning || row.LastTxID == "" || l.details["transactionId"] != row.LastTxID ||
				row.BaselineDigest == "" || l.details["rulesDigest"] != row.BaselineDigest || len(l.details) != 2 {
				t.Fatalf("%d events, %s %v, agent %+v", n, l.level, l.details, row)
			}
		})
	}
}
