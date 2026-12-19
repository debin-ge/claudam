package keys

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
)

// Epoch values (03 §3.7): the high bits count takeovers, the low 31 bits are
// a suffix drawn at random by that takeover, so two instances restored from
// the same state that each take over still end up with different epochs and
// only the larger one can write. Values below 2^32 predate the suffix and
// are a bare count.
const epochShift = 32

// EpochCount is the number of takeovers an epoch stands for.
func EpochCount(e int64) int64 {
	if e < 1<<epochShift {
		return e
	}
	return e >> epochShift
}

// NextEpoch is the epoch of the next takeover after the largest of seen.
func NextEpoch(seen ...int64) int64 {
	var r [4]byte
	_, _ = rand.Read(r[:])
	return nextEpoch(binary.BigEndian.Uint32(r[:]), seen...)
}

func nextEpoch(random uint32, seen ...int64) int64 {
	var top int64
	for _, e := range seen {
		top = max(top, e)
	}
	suffix := int64(random & (1<<31 - 1))
	if suffix == 0 {
		suffix = 1
	}
	return (EpochCount(top)+1)<<epochShift | suffix
}

// EpochLabel is how an epoch is shown to people: "<count>-<suffix in hex>",
// or the bare count for values that have no suffix.
func EpochLabel(e int64) string {
	if e < 1<<epochShift {
		return fmt.Sprint(e)
	}
	return fmt.Sprintf("%d-%08x", e>>epochShift, e&(1<<epochShift-1))
}
