package keys

import "testing"

// TestEpoch follows 03 §3.7: the count goes up by one per takeover, legacy
// values below 2^32 are a bare count, the random suffix makes two takeovers
// from the same state differ, and the order is the order of counts.
func TestEpoch(t *testing.T) {
	cases := []struct {
		seen   []int64
		random uint32
		count  int64
		label  string
	}{
		{[]int64{1, 1}, 0x1a2b3c4d, 2, "2-1a2b3c4d"},
		{[]int64{5}, 0xffffffff, 6, "6-7fffffff"}, // the top bit is dropped
		{[]int64{5, 3, 0}, 0, 6, "6-00000001"},    // the suffix is never 0
		{[]int64{6<<32 | 7, 5}, 9, 7, "7-00000009"},
		{[]int64{1, 6<<32 | 0x7fffffff}, 1, 7, "7-00000001"},
	}
	for _, c := range cases {
		e := nextEpoch(c.random, c.seen...)
		if EpochCount(e) != c.count || EpochLabel(e) != c.label {
			t.Errorf("nextEpoch(%x, %v) = %d (%s), want count %d label %s", c.random, c.seen, e, EpochLabel(e), c.count, c.label)
		}
		for _, s := range c.seen {
			if e <= s {
				t.Errorf("nextEpoch(%v) = %d is not above %d", c.seen, e, s)
			}
		}
		if e >= 1<<53 {
			t.Errorf("%d does not survive a JSON number", e)
		}
	}
	if EpochLabel(5) != "5" || EpochCount(5) != 5 {
		t.Fatalf("legacy epoch: %s %d", EpochLabel(5), EpochCount(5))
	}
	// Two takeovers from the same state draw different suffixes; the
	// later count always wins over any suffix.
	a, b := nextEpoch(1, 5), nextEpoch(2, 5)
	if a == b || nextEpoch(1, a, b) <= max(a, b) {
		t.Fatalf("a %d b %d", a, b)
	}
	if x, y := NextEpoch(5), NextEpoch(5); x == y {
		t.Fatalf("two random takeovers collided: %d", x)
	}
}
