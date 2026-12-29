package proxies_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/resources"
)

func TestPoolRound(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 8)
	states := []string{"Used", "Used", "Free", "Assigned", "Disabled", "Bad", "Duplicate", "Suspect"}
	for i, state := range states {
		e.Exec(`UPDATE proxies SET state = $1 WHERE id = $2`, state, ids[i])
	}
	e.Exec(`UPDATE proxies SET last_checked_at = now(), egress_ip = '1.2.3.55', tenant_id = 'former' WHERE id = $1`, ids[1])
	assign := func(tx pgx.Tx) error {
		_, err := proxies.Assign(e.Ctx, tx, ids[1], "chosen")
		return err
	}
	if err := e.DB.Tx(e.Ctx, assign); resources.CodeOf(err) != resources.CodeConflict {
		t.Fatalf("manual selection skipped the round: %v", err)
	}
	take := func(want int64) error {
		return e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			p, err := proxies.Take(e.Ctx, tx, "next")
			if err == nil && p.ID != want {
				return fmt.Errorf("took %d, want %d", p.ID, want)
			}
			return err
		})
	}
	if err := take(ids[2]); err != nil || e.Proxy(ids[0]).State != proxies.Used {
		t.Fatalf("must take the last free one first: %v", err)
	}
	abort := errors.New("abort")
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		if err := assign(tx); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) || e.Proxy(ids[1]).State != proxies.Used {
		t.Fatalf("rolled back reset: %v", err)
	}
	if err := e.DB.Tx(e.Ctx, assign); err != nil {
		t.Fatal(err)
	}
	p := e.Proxy(ids[1])
	if !p.InUse || p.State != proxies.Assigned || *p.TenantID != "chosen" || p.LastCheckedAt != nil || p.EgressIP != nil {
		t.Fatalf("reassignment: %+v", p)
	}
	if e.Proxy(ids[0]).State != proxies.Free || e.Count(`SELECT count(*) FROM proxy_history WHERE reason = 'RoundReset'`) != 2 {
		t.Fatal("reset did not affect the entire released set exactly once")
	}
	if err := take(ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := take(0); !errors.Is(err, proxies.ErrNoFreeProxy) {
		t.Fatalf("no more released proxies: %v", err)
	}
	for i := 3; i < len(ids); i++ {
		if e.Proxy(ids[i]).State != states[i] {
			t.Errorf("%s changed during reset", states[i])
		}
	}
}

func TestPoolRoundConcurrent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 6)
	e.Exec(`UPDATE proxies SET state = 'Used'`)
	results := make(chan error, len(ids))
	for i := range ids {
		go func() {
			results <- e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
				_, err := proxies.Take(e.Ctx, tx, fmt.Sprintf("t%d", i))
				return err
			})
		}()
	}
	for range ids {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if e.Count(`SELECT count(DISTINCT tenant_id) FROM proxies WHERE state = 'Assigned'`) != len(ids) ||
		e.Count(`SELECT count(*) FROM proxy_history WHERE reason = 'RoundReset'`) != len(ids) {
		t.Fatal("concurrent allocations overlapped")
	}
}

func TestLockedFreeDoesNotReset(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	e.Exec(`UPDATE proxies SET state = 'Used' WHERE id = $1`, ids[0])
	tx, err := e.DB.Pool.Begin(e.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.Ctx)
	if _, err := tx.Exec(e.Ctx, `SELECT id FROM proxies WHERE id = $1 FOR UPDATE`, ids[1]); err != nil {
		t.Fatal(err)
	}
	err = e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, err := proxies.Take(e.Ctx, tx, "waiting")
		return err
	})
	if !errors.Is(err, proxies.ErrNoFreeProxy) {
		t.Fatalf("locked row caused a premature reset: %v", err)
	}
}

func TestPoolSkipsLegacyLiveReference(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	e.Exec(`INSERT INTO tenants (id, phase, proxy_id) VALUES ('aB3xQ9', 'Blocked', $1)`, ids[0])
	e.Exec(`UPDATE proxies SET state = 'Used' WHERE id = $1`, ids[1])
	err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, err := proxies.Assign(e.Ctx, tx, ids[0], "another")
		return err
	})
	if resources.CodeOf(err) != resources.CodeConflict {
		t.Fatalf("assigned an occupied proxy: %v", err)
	}
	err = e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		p, err := proxies.Take(e.Ctx, tx, "another")
		if err == nil && p.ID != ids[1] {
			t.Errorf("selected proxy %d", p.ID)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Temporarily disabling a proxy cannot put it ahead of an unused proxy.
func TestReenablePreservesUsed(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	e.Exec(`UPDATE proxies SET state = 'Used' WHERE id = $1`, ids[0])
	off, on := proxies.Disabled, proxies.Free
	if _, err := proxies.Patch(e.Ctx, e.DB, ids[0], &off, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := proxies.Patch(e.Ctx, e.DB, ids[0], &on, nil); err != nil {
		t.Fatal(err)
	}
	if p := e.Proxy(ids[0]); p.State != proxies.Used {
		t.Errorf("after re-enabling: %s, want Used", p.State)
	}
	for i, want := range []int64{ids[1], ids[0]} {
		err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			p, err := proxies.Take(e.Ctx, tx, fmt.Sprintf("t%d", i))
			if err == nil && p.ID != want {
				t.Errorf("selected %d, want %d", p.ID, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Arrange another committed allocation immediately before the candidate
// lookup, without depending on the timing of two goroutines.
type beforeLookup struct {
	pgx.Tx
	run func()
}

func (b *beforeLookup) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if b.run != nil {
		b.run()
		b.run = nil
	}
	return b.Tx.QueryRow(ctx, sql, args...)
}

func TestLastFreeTakenDuringAllocation(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	e.Exec(`UPDATE proxies SET state = 'Used' WHERE id = $1`, ids[0])
	err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		wrapped := &beforeLookup{Tx: tx, run: func() {
			if err := e.DB.Tx(e.Ctx, func(other pgx.Tx) error {
				_, err := proxies.Assign(e.Ctx, other, ids[1], "first")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}}
		p, err := proxies.Take(e.Ctx, wrapped, "next")
		if err == nil && p.ID != ids[0] {
			t.Errorf("selected %d, want recycled %d", p.ID, ids[0])
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentEgress(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	e.Exec(`UPDATE proxies SET state = 'Assigned'`)
	const ip = "1.2.3.99"
	winner, err := e.DB.Pool.Begin(e.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer winner.Rollback(e.Ctx)
	if first, dup, err := proxies.RecordPass(e.Ctx, winner, ids[0], ip); err != nil || !first || dup {
		t.Fatalf("first result: %v %v %v", first, dup, err)
	}

	other, err := e.DB.Pool.Begin(e.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid := other.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer other.Rollback(e.Ctx)
		first, dup, err := proxies.RecordPass(e.Ctx, other, ids[1], ip)
		if err == nil && (!first || !dup) {
			err = fmt.Errorf("second result: first=%v duplicate=%v", first, dup)
		}
		if err == nil {
			// The outer transaction must remain usable for the swap.
			err = proxies.Transition(e.Ctx, other, ids[1], proxies.Duplicate, "EgressDuplicate", nil)
		}
		if err == nil {
			err = other.Commit(e.Ctx)
		}
		done <- err
	}()
	ctx, cancel := context.WithTimeout(e.Ctx, 5*time.Second)
	defer cancel()
	for {
		var waiting bool
		if err := e.DB.Pool.QueryRow(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := winner.Commit(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if e.Proxy(ids[1]).State != proxies.Duplicate {
		t.Fatal("duplicate not recorded")
	}
}
