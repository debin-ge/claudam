package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

const domain = "claudam.example"

// certs writes what Cloudflare's origin CA, the deployer and a tenant's own
// service would hold: the origin certificate for the wildcard alone, one that
// also names the apex, the origin-pull client certificate with its CA, a
// client certificate of a foreign CA, and the service's self-signed one.
func certs(args []string) {
	dir := args[0]
	must(os.MkdirAll(dir, 0o755))
	ocaKey, oca := issue(dir, "origin-ca", nil, nil, func(c *x509.Certificate) { ca(c) })
	issue(dir, "service-origin", oca, ocaKey, func(c *x509.Certificate) { c.DNSNames = []string{"*." + domain} })
	issue(dir, "with-apex", oca, ocaKey, func(c *x509.Certificate) { c.DNSNames = []string{"*." + domain, domain} })
	pcaKey, pca := issue(dir, "service-origin-pull-ca", nil, nil, func(c *x509.Certificate) { ca(c) })
	issue(dir, "origin-pull", pca, pcaKey, client)
	fcaKey, fca := issue(dir, "foreign-ca", nil, nil, func(c *x509.Certificate) { ca(c) })
	issue(dir, "foreign-pull", fca, fcaKey, client)
	issue(dir, "edge", oca, ocaKey, func(c *x509.Certificate) { c.DNSNames = []string{"*." + domain} })
	issue(dir, "tenant-self-signed", nil, nil, func(c *x509.Certificate) { c.DNSNames = []string{"localhost"} })
}

func ca(c *x509.Certificate) {
	c.IsCA, c.BasicConstraintsValid = true, true
	c.KeyUsage = x509.KeyUsageCertSign
	c.ExtKeyUsage = nil
}

func client(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }

func issue(dir, name string, parent *x509.Certificate, pkey *ecdsa.PrivateKey, mod func(*x509.Certificate)) (*ecdsa.PrivateKey, *x509.Certificate) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	c := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "servicelab " + name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(15, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	mod(c)
	if parent == nil {
		parent, pkey = c, key
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, pkey)
	must(err)
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	must(err)
	must(os.WriteFile(filepath.Join(dir, name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	must(os.WriteFile(filepath.Join(dir, name+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o644))
	out, err := x509.ParseCertificate(der)
	must(err)
	return key, out
}
