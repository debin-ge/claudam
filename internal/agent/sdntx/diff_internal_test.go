package sdntx

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/test/fakepve"
)

// The interfaces-diff recorded on pve01 in R2 (07 §2.6): deleting
// the trial VNet.
const r2Diff = "--- /etc/network/interfaces.d/sdn\t2026-12-09 06:23:20.438793867 +0000\n" +
	"+++ /proc/2130/fd/13\t2026-12-09 06:23:23.380583527 +0000\n" +
	"@@ -1,7 +1 @@\n #version:1\n-\n-auto clTrialA\n-iface clTrialA\n-\tbridge_ports none\n-\tbridge_stp off\n-\tbridge_fd 0\n"

// The shape of the R7 diff (07 §2.12): a new tenant VNet sorted before an
// existing one carries that one's stanza head as trailing context.
const r7Diff = "--- /etc/network/interfaces.d/sdn\t2026-12-10 08:29:40.000000000 +0000\n" +
	"+++ /proc/9/fd/13\t2026-12-10 08:29:44.000000000 +0000\n" +
	"@@ -18,6 +18,12 @@\n" +
	" \tbridge_stp off\n" +
	" \tbridge_fd 0\n" +
	" \n" +
	"+auto tnC8Jn8F\n+iface tnC8Jn8F\n+\tbridge_ports none\n+\tbridge_stp off\n+\tbridge_fd 0\n+\n" +
	" auto tnigamNE\n iface tnigamNE\n \tbridge_ports none\n"

// The interfaces-diff read back on pve01 on 2026-12-16 after the
// libpve-network-perl 1.6.16 upgrade (07 §2.20): only the quoting of the
// SNAT hooks changes.
const requoteDiff = "--- /etc/network/interfaces.d/sdn       2026-12-15 04:35:04.811067409 +0000\n" +
	"+++ /proc/552293/fd/6   2026-12-16 06:36:33.549813030 +0000\n" +
	"@@ -3,8 +3,8 @@\n" +
	" auto plat\n iface plat\n \taddress 10.221.1.1/24\n" +
	"-\tpost-up iptables -t nat -A POSTROUTING -s '10.221.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"-\tpost-down iptables -t nat -D POSTROUTING -s '10.221.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"+\tpost-up iptables -t nat -A POSTROUTING -s 10.221.1.0/24 -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"+\tpost-down iptables -t nat -D POSTROUTING -s 10.221.1.0/24 -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	" \tpost-up iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1\n" +
	" \tpost-down iptables -t raw -D PREROUTING -i fwbr+ -j CT --zone 1\n" +
	" \tbridge_ports none\n" +
	"@@ -15,8 +15,8 @@\n" +
	" auto gwout\n iface gwout\n \taddress 10.200.1.1/24\n" +
	"-\tpost-up iptables -t nat -A POSTROUTING -s '10.200.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"-\tpost-down iptables -t nat -D POSTROUTING -s '10.200.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"+\tpost-up iptables -t nat -A POSTROUTING -s 10.200.1.0/24 -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"+\tpost-down iptables -t nat -D POSTROUTING -s 10.200.1.0/24 -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	" \tpost-up iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1\n" +
	" \tpost-down iptables -t raw -D PREROUTING -i fwbr+ -j CT --zone 1\n" +
	" \tbridge_ports none\n"

// 04 §4.2 step 5: a pair that only requotes a hook is not a change;
// anything else in a hook pair still is.
func TestChangedLinesRequoted(t *testing.T) {
	got, err := changedLines(requoteDiff)
	if err != nil || len(got) != 0 {
		t.Fatalf("readback: %q %v", got, err)
	}
	pair := func(a, b string) string { return "--- a\n+++ b\n@@ -1 +1 @@\n-" + a + "\n+" + b + "\n" }
	snat := "\tpost-up iptables -t nat -A POSTROUTING -s %s -o %s -j SNAT --to-source 203.0.113.121"
	q := func(src, out string) string { return fmt.Sprintf(snat, src, out) }
	for name, c := range map[string]struct{ a, b string }{
		"other uplink":    {q("'10.221.1.0/24'", "vmbr0"), q("10.221.1.0/24", "vmbr1")},
		"other cidr":      {q("'10.221.1.0/24'", "vmbr0"), q("10.221.2.0/24", "vmbr0")},
		"word split":      {q("'10.221.1.0/24 -o x'", "vmbr0"), q("10.221.1.0/24 -o x", "vmbr0")},
		"other hook":      {q("'10.221.1.0/24'", "vmbr0"), strings.Replace(q("10.221.1.0/24", "vmbr0"), "post-up", "pre-up", 1)},
		"not a hook":      {"\taddress '10.0.0.1/24' vmbr0", "\taddress 10.0.0.1/24 vmbr0"},
		"expansion":       {q("'$X'", "vmbr0"), q("$X", "vmbr0")},
		"command":         {q("'10.221.1.0/24'", "vmbr0"), q("10.221.1.0/24", "vmbr0") + "; ip link del vmbr0"},
		"double quoted $": {q(`"$X"`, "vmbr0"), q("$X", "vmbr0")},
		"unclosed":        {q("'10.221.1.0/24", "vmbr0"), q("10.221.1.0/24", "vmbr0")},
		"identical":       {q("10.221.1.0/24", "vmbr0"), q("10.221.1.0/24", "vmbr0")},
	} {
		got, err := changedLines(pair(c.a, c.b))
		if err != nil || len(got) != 2 {
			t.Errorf("%s: %q %v, want both lines", name, got, err)
		}
	}
	// Pairs match by position within one run; an unpaired line stays.
	d := "--- a\n+++ b\n@@ -1,2 +1,3 @@\n-" + q("'a.b'", "vmbr0") + "\n-x\n+" + q("a.b", "vmbr0") + "\n+y\n+z\n"
	if got, err := changedLines(d); err != nil || !slices.Equal(got, []string{"x", "y", "z"}) {
		t.Errorf("mixed run: %q %v", got, err)
	}
	// A context line ends the run: a removal and an addition on either
	// side of it are not a pair.
	d = "--- a\n+++ b\n@@ -1,2 +1,2 @@\n-" + q("'a.b'", "vmbr0") + "\n c\n+" + q("a.b", "vmbr0") + "\n"
	if got, err := changedLines(d); err != nil || len(got) != 2 {
		t.Errorf("split by context: %q %v", got, err)
	}
	// Double quotes around plain text are quoting too.
	if got, _ := changedLines(pair(q(`"10.221.1.0/24"`, "vmbr0"), q("10.221.1.0/24", "vmbr0"))); len(got) != 0 {
		t.Errorf("double quotes: %q", got)
	}
}

func TestChangedLines(t *testing.T) {
	for _, c := range []struct {
		name string
		diff string
		want []string
	}{
		{"empty", "", nil},
		{"r2", r2Diff, []string{"", "auto clTrialA", "iface clTrialA", "\tbridge_ports none", "\tbridge_stp off", "\tbridge_fd 0"}},
		{"r7", r7Diff, []string{"auto tnC8Jn8F", "iface tnC8Jn8F", "\tbridge_ports none", "\tbridge_stp off", "\tbridge_fd 0", ""}},
		// A removed line that itself starts with "--" is not a file header.
		{"dashes", "--- a\n+++ b\n@@ -1,2 +1 @@\n x\n--- y\n", []string{"-- y"}},
		// An empty context line without its space; a "no newline" marker.
		{"marker", "--- a\n+++ b\n@@ -1,3 +1,3 @@\n a\n\n-b\n\\ No newline at end of file\n+c\n", []string{"b", "c"}},
		{"two hunks", "--- a\n+++ b\n@@ -1 +1 @@\n-a\n+b\n@@ -10,0 +11 @@\n+c\n", []string{"a", "b", "c"}},
	} {
		got, err := changedLines(c.diff)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
	for _, bad := range []string{
		"+auto x\n",                           // no header, no hunk (the old fake's shape)
		"--- a\n+++ b\n@@ -1,2 +1,2 @@\n a\n", // hunk shorter than its header
		"--- a\n+++ b\n@@ -1 +1 @@\n a\n b\n", // a line after the hunk that is not a hunk header
		"--- a\n+++ b\n@@ bogus @@\n",
		"--- a\n+++ b\n@@ -1 +1 @@\n*a\n",
	} {
		if got, err := changedLines(bad); err == nil {
			t.Errorf("%q parsed as %q", bad, got)
		}
	}
}

// The fake's dry-run reproduces the R2 recording (the hunk; the header
// carries times): deleting an applied VNet without a subnet.
func TestFakeDryRunMatchesR2(t *testing.T) {
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: time.Millisecond})
	ctx := context.Background()
	tok, err := pc.SDNLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SDNCreate(ctx, "zones", pve.Params{"zone": "cltrial", "type": "simple"}, tok); err != nil {
		t.Fatal(err)
	}
	if err := pc.SDNCreate(ctx, "vnets", pve.Params{"vnet": "clTrialA", "zone": "cltrial"}, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.SDNApply(ctx, tok); err != nil {
		t.Fatal(err)
	}
	srv.WaitIdle(2 * time.Second)
	if d, err := pc.SDNDryRun(ctx); err != nil || d != "" {
		t.Fatalf("no change: %q %v", d, err)
	}
	if tok, err = pc.SDNLock(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pc.SDNDelete(ctx, "vnets/clTrialA", tok); err != nil {
		t.Fatal(err)
	}
	got, err := pc.SDNDryRun(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hunk := func(d string) string { return d[strings.Index(d, "@@"):] }
	if hunk(got) != hunk(r2Diff) || !strings.HasPrefix(got, "--- /etc/network/interfaces.d/sdn\t") {
		t.Fatalf("fake dry-run\n%s\nR2\n%s", got, r2Diff)
	}
}

// The migration's diff (04 §15.4.1): ccplat's stanza goes with its SNAT
// hooks, plat comes without addresses (they come from applied subnets, 07
// §2.30), a tenant VNet's alias changes prefix; gwout is context.
const migrationDiff = "--- /etc/network/interfaces.d/sdn\t2026-12-18 06:00:00.000000000 +0000\n" +
	"+++ /proc/9/fd/13\t2026-12-18 06:00:01.000000000 +0000\n" +
	"@@ -1,13 +1,4 @@\n" +
	" #version:1\n" +
	"-\n" +
	"-auto ccplat\n" +
	"-iface ccplat\n" +
	"-\taddress 10.221.1.1/24\n" +
	"-\tpost-up iptables -t nat -A POSTROUTING -s '10.221.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"-\tpost-down iptables -t nat -D POSTROUTING -s '10.221.1.0/24' -o vmbr0 -j SNAT --to-source 203.0.113.121\n" +
	"-\tbridge_ports none\n" +
	"-\tbridge_stp off\n" +
	"-\tbridge_fd 0\n" +
	" \n" +
	" auto gwout\n" +
	" iface gwout\n" +
	"@@ -18,6 +9,12 @@\n" +
	" \tbridge_stp off\n" +
	" \tbridge_fd 0\n" +
	" \n" +
	"+auto plat\n+iface plat\n+\tbridge_ports none\n+\tbridge_stp off\n+\tbridge_fd 0\n+\n" +
	" auto tnA\n iface tnA\n \tbridge_ports none\n" +
	"@@ -24,3 +21,3 @@\n" +
	" \tbridge_stp off\n" +
	" \tbridge_fd 0\n" +
	"-\talias cc:tenant=A\n" +
	"+\talias claudam:tenant=A\n"

// 04 §4.2 step 5, second exception: the removed lines of a dropped VNet's
// stanza are not checked; nothing else changes.
func TestChangedLinesDropped(t *testing.T) {
	got, err := changedLinesExcept(migrationDiff, []string{"ccplat"})
	want := []string{"", "auto plat", "iface plat", "\tbridge_ports none", "\tbridge_stp off", "\tbridge_fd 0", "", "\talias cc:tenant=A", "\talias claudam:tenant=A"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%q %v, want %q", got, err, want)
	}
	// Without the exception the WAN bridge shows up.
	if all, _ := changedLines(migrationDiff); !slices.ContainsFunc(all, func(l string) bool { return strings.Contains(l, "vmbr0") }) {
		t.Fatalf("vmbr0 lines gone without dropping: %q", all)
	}
	for _, c := range []struct {
		name, diff string
		want       []string
	}{
		// Added lines are never exempt, even in a dropped VNet's name.
		{"added", "--- a\n+++ b\n@@ -1,2 +1,3 @@\n auto ccplat\n iface ccplat\n+\tpost-up x -o vmbr0\n", []string{"\tpost-up x -o vmbr0"}},
		// The stanza header must be in view in the same hunk.
		{"no header", "--- a\n+++ b\n@@ -5,2 +5 @@\n \taddress 10.221.1.1/24\n-\tpost-up x -o vmbr0\n", []string{"\tpost-up x -o vmbr0"}},
		// A blank line ends the stanza: the next one is checked.
		{"next stanza", "--- a\n+++ b\n@@ -1,5 +1,2 @@\n-auto ccplat\n-\tbridge_fd 0\n \n auto gwout\n-\tpost-up y -o vmbr0\n", []string{"\tpost-up y -o vmbr0"}},
		// A removed line of a stanza not dropped is checked.
		{"other stanza", "--- a\n+++ b\n@@ -1,2 +1 @@\n auto gwout\n-\tpost-up y -o vmbr0\n", []string{"\tpost-up y -o vmbr0"}},
	} {
		got, err := changedLinesExcept(c.diff, []string{"ccplat"})
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}
