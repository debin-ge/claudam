// Package reasons makes a test binary fail when a controller published a
// condition whose reason code is not in the tables of 02 §7
// (resources.ReasonAllowed). Use it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(reasons.Main(m)) }
package reasons

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"

	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// Main runs the tests with the check installed and returns the exit code:
// non-zero when a test failed or an unlisted reason was published.
func Main(m *testing.M) int {
	var (
		mu  sync.Mutex
		bad = map[string]bool{}
	)
	reconcile.CheckConditions = func(kind, _ string, c resources.Condition) {
		if !resources.ReasonAllowed(kind, c.Type, c.Status, c.Reason) {
			mu.Lock()
			bad[fmt.Sprintf("%s %s=%s reason %q", kind, c.Type, c.Status, c.Reason)] = true
			mu.Unlock()
		}
	}
	code := m.Run()
	reconcile.CheckConditions = nil
	if len(bad) > 0 {
		l := make([]string, 0, len(bad))
		for k := range bad {
			l = append(l, k)
		}
		sort.Strings(l)
		fmt.Fprintln(os.Stderr, "conditions published with a reason not in 02 §7:")
		for _, k := range l {
			fmt.Fprintln(os.Stderr, "  "+k)
		}
		if code == 0 {
			code = 1
		}
	}
	return code
}
