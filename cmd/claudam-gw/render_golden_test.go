package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/guest/gwapi"
)

// goldenInput is a fixed, valid apply input.
func goldenInput(icmp bool, ports ...int) *gwapi.ApplyInput {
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
	if len(ports) > 0 {
		in.Services = &gwapi.Services{AllowFrom: "10.200.1.1", Ports: ports}
	}
	return in
}

// The rules of a gateway without ping egress must not change from one
// claudam-gw to the next (08 rule 5.19: recipe 2 behaviour is kept), nor may
// any file of a gateway without service ports (08 rule 5.20: sing-box.json
// and interfaces were written by the claudam-gw of recipe 3). The rules with
// each are reviewed as a whole. CLAUDAM_UPDATE_GOLDEN=1 rewrites the files.
func TestRenderGolden(t *testing.T) {
	nft := func(r rendered) []byte { return r.nftables }
	singBox := func(r rendered) []byte { return r.singBox }
	interfaces := func(r rendered) []byte { return r.interfaces }
	for _, c := range []struct {
		name string
		in   *gwapi.ApplyInput
		part func(rendered) []byte
	}{
		{"nftables-noicmp.nft", goldenInput(false), nft},
		{"nftables-icmp.nft", goldenInput(true), nft},
		{"nftables-services.nft", goldenInput(true, 3456, 8080, 40000), nft},
		{"sing-box.json", goldenInput(true), singBox},
		{"sing-box-services.json", goldenInput(true, 3456, 8080, 40000), singBox},
		{"interfaces", goldenInput(true), interfaces},
		{"interfaces", goldenInput(true, 3456, 8080, 40000), interfaces},
	} {
		r, err := render(c.in, "eth0", "eth1")
		if err != nil {
			t.Fatal(err)
		}
		got := c.part(r)
		p := filepath.Join("testdata", c.name)
		if os.Getenv("CLAUDAM_UPDATE_GOLDEN") == "1" {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != string(got) {
			t.Fatalf("%s changed:\n%s", c.name, got)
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
