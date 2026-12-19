package sync

import (
	"testing"
	"time"
)

// TestReconnectBackoff follows 03 §3.1: 2, 4, 8 … at most 60 s; a session
// that stayed connected for at least 60 s starts the schedule over, a
// shorter one does not; a planned restart starts it over too.
func TestReconnectBackoff(t *testing.T) {
	const s = time.Second
	type step struct {
		connectedFor time.Duration // -1: planned restart (reset)
		wait         time.Duration
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"never connects: doubles up to 60 s", []step{
			{0, 2 * s}, {0, 4 * s}, {0, 8 * s}, {0, 16 * s}, {0, 32 * s}, {0, 60 * s}, {0, 60 * s},
		}},
		{"long session after many failures starts over (R12 step 8)", []step{
			{0, 2 * s}, {0, 4 * s}, {0, 8 * s}, {0, 16 * s}, {0, 32 * s}, {0, 60 * s},
			{3 * time.Hour, 2 * s}, {0, 4 * s},
		}},
		{"exactly 60 s counts as stable", []step{
			{0, 2 * s}, {0, 4 * s}, {0, 8 * s}, {60 * s, 2 * s},
		}},
		{"short sessions keep backing off", []step{
			{5 * s, 2 * s}, {5 * s, 4 * s}, {59 * s, 8 * s}, {1 * s, 16 * s},
		}},
		{"planned restart starts over", []step{
			{0, 2 * s}, {0, 4 * s}, {0, 8 * s}, {-1, 0}, {0, 2 * s},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var b reconnectBackoff
			b.reset()
			failures := 0
			for i, st := range c.steps {
				if st.connectedFor < 0 {
					b.reset()
					failures = 0
					continue
				}
				if st.connectedFor >= stableSession {
					failures = 0
				}
				failures++
				if got := b.failed(st.connectedFor); got != st.wait {
					t.Fatalf("step %d (connected %v): wait %v, want %v", i, st.connectedFor, got, st.wait)
				}
				if b.failures != failures {
					t.Fatalf("step %d: failures %d, want %d", i, b.failures, failures)
				}
			}
		})
	}
}
