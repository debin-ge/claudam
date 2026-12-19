package sync

import (
	"testing"
	"time"

	"claudam/internal/control/keys"
	"claudam/internal/pki"
	"claudam/internal/store/pg"
)

// 03 §3.6: renew once less than 30 days are left.
func TestCertsDue(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	for _, c := range []struct {
		notAfter *time.Time
		due      bool
	}{
		{nil, false},
		{at(keys.AgentCertValidity), false},
		{at(RenewBefore + time.Hour), false},
		{at(RenewBefore - time.Hour), true},
		{at(-time.Hour), true},
	} {
		if got := agentCertDue(pg.Agent{CertNotAfter: c.notAfter}, now); got != c.due {
			t.Errorf("agent not after %v: due %v", c.notAfter, got)
		}
	}
	ca, err := pki.NewCA("ca", 365*24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "c", Usage: pki.ClientAuth, Validity: 60 * 24 * time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	if clientCertDue(leaf.CertPEM, now) || clientCertDue(leaf.CertPEM, now.Add(29*24*time.Hour)) {
		t.Error("client certificate due too early")
	}
	if !clientCertDue(leaf.CertPEM, now.Add(31*24*time.Hour)) {
		t.Error("client certificate not due")
	}
}
