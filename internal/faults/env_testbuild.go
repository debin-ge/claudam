//go:build fakeresource

package faults

import (
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
)

// ExitCode is the exit status used when an injected crash ends the process.
const ExitCode = 86

func init() {
	point := os.Getenv("CLAUDAM_FAULT_POINT")
	if point == "" {
		return
	}
	n := int64(1)
	if s := os.Getenv("CLAUDAM_FAULT_HIT"); s != "" {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			n = v
		}
	}
	var hits atomic.Int64
	hook = func(p string) {
		if p != point {
			return
		}
		if hits.Add(1) == n {
			fmt.Fprintf(os.Stderr, "fault injection: exiting at %s\n", p)
			os.Exit(ExitCode)
		}
	}
}
