package gwapi

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/config-digest.json (only when a digest change is intended and migrated)")

func goldenInput() ApplyInput {
	udp := true
	return ApplyInput{Schema: Schema, Tenant: "k7m2q9x4",
		Egress: Egress{MAC: "BC:24:11:00:00:01", Address: "10.200.1.21/24", Gateway: "10.200.1.1"},
		Inner:  Inner{MAC: "BC:24:11:00:00:02", Address: "10.210.0.1/30", WorkAddress: "10.210.0.2"},
		Proxy:  Proxy{Address: "1.2.3.161", Port: 1080, UDP: &udp, SecretVersion: 3},
		Relay:  Relay{Port: 2222, AllowFrom: "10.221.1.2", Target: "10.210.0.2:22"},
		Limits: Limits{MaxConnections: 4096, NewTCPPerSecond: 200, NewUDPPerSecond: 200},
		DNS:    DNS{DoH: "https://1.1.1.1/dns-query"}}
}

// The agent stores configDigest and compares it with what the gateway
// reports, so a fixed input must give the same digest in every version
// (CLAUDE.md; 04 §6.4). Credentials never take part.
func TestConfigDigestGolden(t *testing.T) {
	in := goldenInput()
	d, err := ConfigDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	type golden struct {
		Input  ApplyInput `json:"input"`
		Digest string     `json:"digest"`
	}
	const path = "testdata/config-digest.json"
	if *update {
		b, _ := json.MarshalIndent(golden{in, d}, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if got, _ := ConfigDigest(g.Input); got != g.Digest || d != g.Digest {
		t.Fatalf("digest changed: stored %s, now %s / %s", g.Digest, got, d)
	}
	withCreds := in
	withCreds.Proxy.Username, withCreds.Proxy.Password = "fixture-user", "fixture-not-a-secret"
	withCreds.ConfigDigest = "sha256:anything"
	if got, _ := ConfigDigest(withCreds); got != d {
		t.Fatal("credentials or configDigest changed the digest")
	}
	bumped := in
	bumped.Proxy.SecretVersion++
	if got, _ := ConfigDigest(bumped); got == d {
		t.Fatal("secretVersion does not take part")
	}
}

// The apply input reaches the gateway through PVE's input-data, which only
// carries ASCII intact (07 §2.1). Credentials may hold any characters.
func TestMarshalInputASCII(t *testing.T) {
	in := goldenInput()
	in.Proxy.Username, in.Proxy.Password = "fixture-user", "fixture-pass"
	plain, _ := json.Marshal(in)
	if got, err := MarshalInput(in); err != nil || string(got) != string(plain) {
		t.Fatalf("ASCII input changed: %s %v", got, err)
	}
	in.Proxy.Username, in.Proxy.Password = "usér", "pä<ss>&中-😀"
	got, err := MarshalInput(in)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range got {
		if b >= 0x80 {
			t.Fatalf("byte %d of %s is not ASCII", i, got)
		}
	}
	var back ApplyInput
	if err := json.Unmarshal(got, &back); err != nil || back.Proxy.Username != in.Proxy.Username || back.Proxy.Password != in.Proxy.Password {
		t.Fatalf("round trip: %+v %v", back.Proxy, err)
	}
}
