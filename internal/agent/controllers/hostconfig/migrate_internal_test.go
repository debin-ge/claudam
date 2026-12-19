package hostconfig

import (
	"slices"
	"testing"

	"claudam/internal/agent/vmfw"
)

func rule(port, comment string) vmfw.Rule {
	return vmfw.Rule{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", DPort: port, Enable: true, Comment: comment}
}

// Every state the add-on-top, delete-below rewrite of three marked rules
// passes through is rewritten to the relabelled original (04 §15.4.3).
func TestRelabelRulesInterrupted(t *testing.T) {
	old := []vmfw.Rule{rule("1", "cc:a"), rule("2", "cc:b"), rule("3", "cc:c")}
	want := []vmfw.Rule{rule("1", "claudam:a"), rule("2", "claudam:b"), rule("3", "claudam:c")}
	n := len(old)
	var states [][]vmfw.Rule
	for k := 0; k <= n; k++ { // k of the new rules added on top
		states = append(states, append(slices.Clone(want[n-k:]), old...))
	}
	for j := n - 1; j >= 1; j-- { // old rules left below after deleting
		states = append(states, append(slices.Clone(want), old[:j]...))
	}
	for _, have := range states {
		if got := relabelRules(have); !slices.Equal(got, want) {
			t.Errorf("%v: got %v", comments(have), comments(got))
		}
	}
	if got := relabelRules(want); got != nil {
		t.Errorf("done: got %v", comments(got))
	}
	if got := relabelRules(nil); got != nil {
		t.Errorf("no rules: got %v", comments(got))
	}
}

// Rules without a marker, or a mix the rewrite does not leave, are
// relabelled in place; a rule the owner commented is left as it is.
func TestRelabelRulesInPlace(t *testing.T) {
	for _, c := range []struct {
		have, want []vmfw.Rule
	}{
		{[]vmfw.Rule{rule("1", "cc:a"), rule("2", "mine"), rule("3", "")}, []vmfw.Rule{rule("1", "claudam:a"), rule("2", "mine"), rule("3", "")}},
		{[]vmfw.Rule{rule("1", "claudam:a"), rule("2", "cc:x")}, []vmfw.Rule{rule("1", "claudam:a"), rule("2", "claudam:x")}},
		{[]vmfw.Rule{rule("1", "cc:a"), rule("2", "claudam:b")}, []vmfw.Rule{rule("1", "claudam:a"), rule("2", "claudam:b")}},
	} {
		if got := relabelRules(c.have); !slices.Equal(got, c.want) {
			t.Errorf("%v: got %v, want %v", comments(c.have), comments(got), comments(c.want))
		}
	}
	if got := relabelRules([]vmfw.Rule{rule("1", "mine"), rule("2", "claudam:b")}); got != nil {
		t.Errorf("nothing to relabel: got %v", comments(got))
	}
}

func comments(rs []vmfw.Rule) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.DPort+"/"+r.Comment)
	}
	return out
}

func TestRelabel(t *testing.T) {
	for in, want := range map[string]string{
		"cc:tenant=A1b2C3": "claudam:tenant=A1b2C3",
		"cc:tenant=A1b2C3;role=work;inc=2;delivered=2": "claudam:tenant=A1b2C3;role=work;inc=2;delivered=2",
		"cc:platform=ap;inc=1":                         "claudam:platform=ap;inc=1",
		"cc:platform":                                  "claudam:platform",
	} {
		if got, ok := relabel(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "claudam:tenant=A", "cc:", "someone's VM", "cc:role=gw"} {
		if got, ok := relabel(in); ok {
			t.Errorf("%q relabelled to %q", in, got)
		}
	}
}

func TestBridgeTo(t *testing.T) {
	got, ok := bridgeTo("virtio=BC:24:11:00:00:AA,bridge=ccplat,firewall=1", "ccplat", "plat")
	if !ok || got != "virtio=BC:24:11:00:00:AA,bridge=plat,firewall=1" {
		t.Fatalf("%q %v", got, ok)
	}
	for _, v := range []string{"virtio=BC:24:11:00:00:AA,bridge=plat,firewall=1", "virtio=BC:24:11:00:00:AA,bridge=ccplat2", ""} {
		if got, ok := bridgeTo(v, "ccplat", "plat"); ok || got != v {
			t.Errorf("%q: %q %v", v, got, ok)
		}
	}
}
