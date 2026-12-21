package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/guest/gwapi"
)

// goldenInput is a fixed, valid apply input.
func goldenInput(icmp bool) *gwapi.ApplyInput {
	udp := true
	in := &gwapi.ApplyInput{Schema: 1, Tenant: "aB3xQ9", ConfigDigest: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		Egress: gwapi.Egress{MAC: "BC:24:11:AA:BB:01", Address: "10.200.1.17/24", Gateway: "10.200.1.1"},
		Inner:  gwapi.Inner{MAC: "BC:24:11:AA:BB:02", Address: "10.210.0.1/30", WorkAddress: "10.210.0.2"},
		Proxy:  gwapi.Proxy{Address: "1.2.3.161", Port: 17842, UDP: &udp, Username: "u", Password: "p", SecretVersion: 2},
		Relay:  gwapi.Relay{Port: 2222, AllowFrom: "10.221.1.2", Target: "10.210.0.2:22"},
		Limits: gwapi.Limits{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100},
		DNS:    gwapi.DNS{DoH: "1.1.1.1"}}
	if icmp {
		in.ICMP = &gwapi.ICMP{HostAddress: "203.0.113.121"}
	}
	return in
}

// The rules of a gateway without ping egress must not change from one
// claudam-gw to the next (08 rule 5.19: recipe 2 behaviour is kept), and
// the ping egress rules are reviewed as a whole. CLAUDAM_UPDATE_GOLDEN=1
// rewrites the files.
func TestRenderGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		icmp bool
	}{{"nftables-noicmp.nft", false}, {"nftables-icmp.nft", true}} {
		r, err := render(goldenInput(c.icmp), "eth0", "eth1")
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join("testdata", c.name)
		if os.Getenv("CLAUDAM_UPDATE_GOLDEN") == "1" {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, r.nftables, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != string(r.nftables) {
			t.Fatalf("%s changed:\n%s", c.name, r.nftables)
		}
	}
}

// apply takes icmp (recipe 3) and renders the ping egress rules; a bad
// host address is refused before anything is written.
func TestApplyICMP(t *testing.T) {
	e, _, out := newEnv(t)
	bad := input(t, func(m map[string]any) { m["icmp"] = map[string]any{"hostAddress": "not-an-ip"} })
	if o, code := doApply(t, e, out, bad); code != gwapi.ExitInvalid || o.Stage != gwapi.StageValidate || !strings.Contains(o.Error, "icmp.hostAddress") {
		t.Fatalf("bad icmp: %d %+v", code, o)
	}
	extra := input(t, func(m map[string]any) { m["icmp"] = map[string]any{"hostAddress": "203.0.113.121", "rate": 1} })
	if _, code := doApply(t, e, out, extra); code != gwapi.ExitInvalid {
		t.Fatalf("unknown icmp field accepted: %d", code)
	}
	o, code := doApply(t, e, out, input(t, func(m map[string]any) { m["icmp"] = map[string]any{"hostAddress": "203.0.113.121"} }))
	if code != 0 || !o.OK {
		t.Fatalf("apply with icmp: %d %+v", code, o)
	}
	nft, _ := os.ReadFile(e.abs(FileNftables))
	for _, want := range []string{"define HOST_IP = 203.0.113.121", "icmp type echo-request accept", "masquerade"} {
		if !strings.Contains(string(nft), want) {
			t.Fatalf("nftables lacks %q:\n%s", want, nft)
		}
	}
}

// The icmp field changes the digest only when present (02 §1.2).
func TestConfigDigestICMP(t *testing.T) {
	without, err := gwapi.ConfigDigest(*goldenInput(false))
	if err != nil {
		t.Fatal(err)
	}
	with, err := gwapi.ConfigDigest(*goldenInput(true))
	if err != nil || with == without {
		t.Fatalf("digest with icmp %s, without %s, %v", with, without, err)
	}
}
