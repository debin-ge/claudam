package resources

import (
	"testing"
	"time"
)

// 01 §5.1: within 1 minute Online, 1 to 10 minutes Stale, longer or never
// Offline. The bounds belong to the younger state.
func TestConnectionState(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	for _, c := range []struct {
		last *time.Time
		want string
	}{
		{nil, ConnOffline},
		{ago(0), ConnOnline},
		{ago(30 * time.Second), ConnOnline},
		{ago(time.Minute), ConnOnline},
		{ago(time.Minute + time.Second), ConnStale},
		{ago(10 * time.Minute), ConnStale},
		{ago(10*time.Minute + time.Second), ConnOffline},
		{ago(48 * time.Hour), ConnOffline},
		// A contact stamped ahead of this clock (the database's now()
		// against ours) is recent, not stale.
		{ago(-5 * time.Second), ConnOnline},
	} {
		if got := ConnectionState(c.last, now); got != c.want {
			var age any = "never"
			if c.last != nil {
				age = now.Sub(*c.last)
			}
			t.Errorf("contact %v ago: %s, want %s", age, got, c.want)
		}
	}
}
