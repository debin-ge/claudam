// Package conformance runs the same cases against the fake PVE and, when
// asked to, against a real PVE (06 §3). This file is the read-only part
// (10 M2-11): nothing here writes.
//
// Real PVE (manual, after each PVE upgrade; 06 §3): run on the admin
// computer, over 8006, with a temporary token of the agent's role
// (user claudam-conformance@pve, role ClaudamAgent on /, no privilege separation):
//
//	CLAUDAM_CONFORMANCE_PVE=https://<host address>:8006
//	CLAUDAM_CONFORMANCE_TOKEN_FILE=$PWD/deploy/keys/conformance.token (absolute: go test runs in the package directory)
//	CLAUDAM_CONFORMANCE_FINGERPRINT=<hosts.pve_cert_fp>
//	CLAUDAM_CONFORMANCE_NODE=pve01
//
// The token is read from the file, never from the environment or the
// command line (CLAUDE.md rule 6).
package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/probe"
	"claudam/internal/agent/setup"
	"claudam/internal/core"
	"claudam/test/fakepve"
)

type target struct {
	name string
	c    *pve.Client
	node string
	// srv is the fake behind c; nil for the real PVE.
	srv *fakepve.Server
}

func targets(t *testing.T) []target {
	t.Helper()
	var out []target
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	out = append(out, target{"fake", pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent",
		TokenSecret: "s3cret", CertFingerprint: fp, RequestTimeout: 10 * time.Second}), "pve01", srv})
	if ep := os.Getenv("CLAUDAM_CONFORMANCE_PVE"); ep != "" {
		id, secret, err := pve.LoadToken(os.Getenv("CLAUDAM_CONFORMANCE_TOKEN_FILE"))
		if err != nil {
			t.Fatalf("CLAUDAM_CONFORMANCE_TOKEN_FILE: %v", err)
		}
		node := os.Getenv("CLAUDAM_CONFORMANCE_NODE")
		out = append(out, target{"real", pve.New(pve.Config{Endpoint: ep, Node: node, TokenID: id, TokenSecret: secret,
			CertFingerprint: os.Getenv("CLAUDAM_CONFORMANCE_FINGERPRINT"), RequestTimeout: 30 * time.Second}), node, nil})
	}
	return out
}

// TestReadOnly runs every read the agent depends on and checks the facts
// the agent relies on (07 §2), on each target.
func TestReadOnly(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			c := tg.c
			ver, err := c.Version(ctx)
			if err != nil || ver == "" {
				t.Fatalf("version: %q %v", ver, err)
			}
			var nodes []map[string]any
			if err := c.Get(ctx, "/nodes", nil, &nodes); err != nil || len(nodes) != 1 || pve.Str(nodes[0]["node"]) != tg.node {
				t.Fatalf("nodes: %v %v", nodes, err)
			}
			ns, err := c.NodeStatus(ctx)
			if err != nil || ns.Threads <= 0 || ns.MemoryBytes <= 0 || ns.Kernel == "" {
				t.Fatalf("node status: %+v %v", ns, err)
			}
			if _, err := c.ListVMs(ctx); err != nil {
				t.Fatalf("list VMs: %v", err)
			}
			cfg, found, err := c.StorageConfig(ctx, "local")
			if err != nil || !found || cfg["type"] != "dir" {
				t.Fatalf("storage local: %v %v %v", cfg, found, err)
			}
			if st, err := c.StorageStatus(ctx, "local"); err != nil || st.Total <= 0 {
				t.Fatalf("storage status: %+v %v", st, err)
			}
			if _, _, err := c.StorageConfig(ctx, "claudam-no-such-storage"); err != nil {
				t.Fatalf("missing storage must read as not found, not an error: %v", err)
			}
			br, err := c.Bridges(ctx)
			if err != nil {
				t.Fatalf("bridges: %v", err)
			}
			if _, ok := br["vmbr0"]; !ok {
				t.Fatalf("vmbr0 missing: %v", br)
			}
			for _, kind := range []string{"zones", "vnets"} {
				for _, pending := range []bool{false, true} {
					if _, err := c.SDNObjects(ctx, kind, pending); err != nil {
						t.Fatalf("sdn %s pending=%v: %v", kind, pending, err)
					}
				}
			}
			for _, scope := range []string{"/cluster/firewall", c.N("/firewall")} {
				if _, err := c.FirewallOptions(ctx, scope); err != nil {
					t.Fatalf("firewall options %s: %v", scope, err)
				}
				if _, err := c.FirewallRules(ctx, scope); err != nil {
					t.Fatalf("firewall rules %s: %v", scope, err)
				}
			}
			if _, err := c.IPSets(ctx, "/cluster/firewall"); err != nil {
				t.Fatalf("ipsets: %v", err)
			}
			if _, err := c.Pools(ctx); err != nil {
				t.Fatalf("pools: %v", err)
			}
			if _, err := c.AptRepositories(ctx); err != nil {
				t.Fatalf("apt repositories: %v", err)
			}
			if _, err := c.Tasks(ctx, "", "", "", 0); err != nil {
				t.Fatalf("tasks: %v", err)
			}
			// The token holds the whole agent role on / (04 §3.2).
			var perms map[string]map[string]any
			if err := c.Get(ctx, "/access/permissions", nil, &perms); err != nil {
				t.Fatalf("permissions: %v", err)
			}
			for _, p := range setup.Privileges {
				if _, ok := perms["/"][p]; !ok && p != setup.AccessNetwork {
					t.Errorf("token lacks %s on /", p)
				}
			}
			// Nothing in the platform ranges unless the platform put it there.
			vms, _ := c.ListVMs(ctx)
			for _, vm := range vms {
				if role, _ := core.ClassifyVMID(1, vm.VMID); role != core.VMIDOutside {
					if _, ours := core.VMNameFamily(vm.Name); ours {
						continue
					}
					t.Logf("VM %d (%s) inside a platform range", vm.VMID, vm.Name)
				}
			}
		})
	}
}

// TestRecordedShapes compares the fake PVE's answers with responses
// recorded on the real host (`claudam-agent probe --record`, 10 M2-10): every
// key path the real PVE returns must also appear in the fake's answer for
// the same request. The fake is first given one object of each kind the
// recordings were taken with (06 §3): an empty collection shows no keys.
// Without recordings the test is skipped.
func TestRecordedShapes(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "pve-9.3.1")
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) == 0 {
		t.Skip("no recordings in testdata/pve-9.3.1 yet (owner window R1)")
	}
	tg := targets(t)[0]
	ctx := context.Background()
	seed(t, ctx, tg.c)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var rec probe.Recording
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if rec.Status != 200 {
			continue
		}
		var want struct {
			Data any `json:"data"`
		}
		if json.Unmarshal(rec.Body, &want) != nil {
			continue
		}
		path, query, _ := strings.Cut(rec.Path, "?")
		var got any
		q := map[string][]string{}
		for kv := range strings.SplitSeq(query, "&") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				q[k] = append(q[k], v)
			}
		}
		if err := tg.c.Get(ctx, path, q, &got); err != nil {
			t.Errorf("%s: the fake does not answer: %v", rec.Path, err)
			continue
		}
		if path == "/access/permissions" {
			// Keyed by ACL path: compare the privileges on / only.
			want.Data, got = onlyRoot(want.Data), onlyRoot(got)
		}
		var missing []string
		for _, k := range diff(keyPaths(want.Data, ""), keyPaths(got, "")) {
			if !notRead(rec.Path, k) {
				missing = append(missing, k)
			}
		}
		if len(missing) > 20 {
			missing = append(missing[:20], fmt.Sprintf("… %d more", len(missing)-20))
		}
		if len(missing) > 0 {
			t.Errorf("%s: the fake lacks %s", rec.Path, strings.Join(missing, ", "))
		}
	}
}

// unread lists keys the real PVE returns and the fake leaves out, per
// recorded request. None of them is read by internal/agent/executors/pve;
// the rest are there only because of what the recorded host held (a ping
// rule, tags, a running VM). A key not listed here fails the test, so a PVE
// upgrade that adds one gets looked at. "digest" is left out everywhere:
// the agent never sends it back.
var unread = map[string][]string{
	"/cluster/firewall/aliases":    {"[].ipversion"},
	"/cluster/sdn/vnets":           {"[].type"},
	"/cluster/sdn/vnets?pending=1": {"[].type"},
	"/nodes": {"[].cpu", "[].disk", "[].id", "[].level", "[].maxcpu", "[].maxdisk", "[].maxmem", "[].mem",
		"[].ssl_fingerprint", "[].uptime"},
	"/nodes/pve01/apt/repositories": {".errors", ".infos", ".standard-repos", ".files[].file-type",
		".files[].repositories[].Comment", ".files[].repositories[].FileType", ".files[].repositories[].Options",
		".files[].repositories[].Suites", ".files[].repositories[].URIs"},
	"/nodes/pve01/firewall/rules": {"[].icmp-type", "[].ipversion", "[].log"},
	"/nodes/pve01/qemu": {"[].cpu", "[].disk", "[].maxdisk", "[].mem", "[].memhost", "[].netin", "[].netout",
		"[].pid", "[].pressure", "[].serial", "[].tags", "[].uptime"},
	"/nodes/pve01/storage/local/status": {".shared"},
	"/storage":       {"[].is_mountpoint", "[].nodes", "[].prune-backups"},
	"/storage/local": {".prune-backups"},
}

func notRead(path, key string) bool {
	if strings.HasSuffix(key, ".digest") {
		return true
	}
	for _, p := range unread[path] {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

func onlyRoot(v any) any {
	if m, ok := v.(map[string]any); ok {
		return map[string]any{"/": m["/"]}
	}
	return v
}

// keyPaths lists object key paths; array elements collapse into "[]".
func keyPaths(v any, prefix string) map[string]bool {
	out := map[string]bool{}
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			p := prefix + "." + k
			out[p] = true
			for kp := range keyPaths(x, p) {
				out[kp] = true
			}
		}
	case []any:
		for _, x := range t {
			for kp := range keyPaths(x, prefix+"[]") {
				out[kp] = true
			}
		}
	}
	return out
}

func diff(want, got map[string]bool) []string {
	var out []string
	for k := range want {
		if !got[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// seed gives the fake what the real host had when it was recorded: a
// firewall that is on, an alias, a host rule, a pool, an applied SDN zone
// and VNet, and a VM.
func seed(t *testing.T, ctx context.Context, c *pve.Client) {
	t.Helper()
	must := func(what string, err error) {
		if err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	must("pool", c.CreatePool(ctx, "plat"))
	must("alias", c.CreateAlias(ctx, "/cluster/firewall", "local_network", "192.0.2.10"))
	must("host rule", c.AddFirewallRule(ctx, c.N("/firewall"), pve.Params{"pos": 0, "type": "in", "action": "ACCEPT",
		"iface": "vmbr0", "proto": "tcp", "dport": "22", "enable": 1, "comment": "claudam:base ssh"}))
	must("firewall options", c.SetFirewallOptions(ctx, "/cluster/firewall", pve.Params{"enable": 1, "policy_in": "DROP", "policy_out": "ACCEPT"}))
	tok, err := c.SDNLock(ctx)
	must("sdn lock", err)
	must("zone", c.SDNCreate(ctx, "zones", pve.Params{"zone": "ccz", "type": "simple"}, tok))
	must("vnet", c.SDNCreate(ctx, "vnets", pve.Params{"vnet": "tn1", "zone": "ccz", "alias": "cc tenant 1", "isolate-ports": 1}, tok))
	wait := func(what, upid string, err error) {
		must(what, err)
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			st, err := c.TaskStatus(ctx, upid)
			must(what+" task", err)
			if !st.Running {
				if st.ExitStatus != "OK" {
					t.Fatalf("seed %s: task ended %q", what, st.ExitStatus)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed %s: task did not finish", what)
			}
		}
	}
	upid, err := c.SDNApply(ctx, tok)
	wait("sdn apply", upid, err)
	upid, err = c.CreateVM(ctx, pve.Params{"vmid": 12001, "name": "claudam-gw-1", "memory": 256, "cores": 1, "pool": "plat"})
	wait("vm", upid, err)
}
