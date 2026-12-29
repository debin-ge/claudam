package fixture

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"claudam/internal/pki"
	"claudam/internal/resources"
)

// MeridianIdentity is an ephemeral pair, never a stored fixture.
func MeridianIdentity() resources.MeridianKeyData {
	return MeridianIdentityFor("m-" + strings.Repeat("a", 48) + ".origin.invalid")
}

func MeridianIdentityFor(name string) resources.MeridianKeyData {
	ca, err := pki.NewCA("test", 24*time.Hour, time.Now())
	if err != nil {
		panic(err)
	}
	leaf, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "Meridian origin", DNSNames: []string{name}, Usage: pki.ServerAuth, Validity: time.Hour}, time.Now())
	if err != nil {
		panic(err)
	}
	var k [32]byte
	rand.Read(k[:])
	return resources.MeridianKeyData{Key: hex.EncodeToString(k[:]), Name: name, CA: string(ca.CertPEM), Cert: string(leaf.CertPEM), PrivateKey: string(leaf.KeyPEM)}
}
