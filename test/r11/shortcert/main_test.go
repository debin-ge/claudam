package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"claudam/internal/control/keys"
	"claudam/internal/pki"
)

func TestShortCertKeepsPin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	now := time.Now()
	d, _, err := keys.Ensure(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	pin := d.ClientPin()
	if err := run(dir, 10*24*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	d2, err := keys.Load(dir)
	if err != nil {
		t.Fatalf("keys directory no longer loads: %v", err)
	}
	if d2.ClientPin() != pin {
		t.Fatalf("pin changed: %s -> %s", pin, d2.ClientPin())
	}
	c, err := pki.ParseCert(d2.ClientPair().CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	if left := c.NotAfter.Sub(now); left > 10*24*time.Hour || left < 9*24*time.Hour {
		t.Fatalf("lifetime left %s, want about 10 days", left)
	}
	if err := pki.SignedBy(d2.ClientPair().CertPEM, d2.ControlCA.CertPEM, pki.ClientAuth, now); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, keys.ClientCert)); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("mode %v, %v", fi.Mode().Perm(), err)
	}
}

func TestShortCertRefusesDuringRotation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	now := time.Now()
	d, _, err := keys.Ensure(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	next, err := d.IssueClient(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RotateClient(next); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, keys.ClientCert))
	if err := run(dir, 10*24*time.Hour, now); err == nil {
		t.Fatal("re-signed during an unfinished rotation")
	}
	after, _ := os.ReadFile(filepath.Join(dir, keys.ClientCert))
	if string(before) != string(after) {
		t.Fatal("client certificate changed")
	}
}
