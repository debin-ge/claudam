// Command shortcert is an R11 drill aid (06 M7 "续期"): it re-signs the
// controller's client certificate with the same key and a short lifetime,
// so the next start of claudam-control finds it due and rotates it through the
// normal path (03 §3.6). The key and therefore the SPKI pin the agents
// accept do not change. Run it on the controller's machine with claudam-control
// stopped. It prints validity dates and the public pin only.
//
//	go run ./test/r11/shortcert -dir deploy/keys -days 10
package main

import (
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"claudam/internal/control/keys"
	"claudam/internal/pki"
)

func main() {
	dir := flag.String("dir", "deploy/keys", "controller keys directory")
	days := flag.Int("days", 10, "lifetime of the re-signed certificate in days")
	flag.Parse()
	if err := run(*dir, time.Duration(*days)*24*time.Hour, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "shortcert:", err)
		os.Exit(1)
	}
}

func run(dir string, life time.Duration, now time.Time) error {
	if life <= 0 {
		return errors.New("lifetime must be positive")
	}
	if _, err := os.Stat(filepath.Join(dir, keys.PrevClientCert)); err == nil {
		return errors.New("a client certificate rotation is unfinished (" + keys.PrevClientCert + " exists)")
	}
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	caCertPEM, err := read(keys.ControlCACert)
	if err != nil {
		return err
	}
	caKeyPEM, err := read(keys.ControlCAKey)
	if err != nil {
		return err
	}
	oldPEM, err := read(keys.ClientCert)
	if err != nil {
		return err
	}
	keyPEM, err := read(keys.ClientKey)
	if err != nil {
		return err
	}
	if !pki.KeyMatches(oldPEM, keyPEM) || !pki.KeyMatches(caCertPEM, caKeyPEM) {
		return errors.New("certificate and key files do not match")
	}
	caCert, err := pki.ParseCert(caCertPEM)
	if err != nil {
		return err
	}
	caKey, err := parseKey(caKeyPEM)
	if err != nil {
		return fmt.Errorf("%s: %w", keys.ControlCAKey, err)
	}
	old, err := pki.ParseCert(oldPEM)
	if err != nil {
		return err
	}
	sn, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	tpl := &x509.Certificate{
		SerialNumber: sn, Subject: pkix.Name{CommonName: old.Subject.CommonName},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(life),
		KeyUsage: old.KeyUsage, ExtKeyUsage: old.ExtKeyUsage,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, old.PublicKey, caKey)
	if err != nil {
		return err
	}
	newPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := pki.SignedBy(newPEM, caCertPEM, pki.ClientAuth, now); err != nil {
		return fmt.Errorf("re-signed certificate does not verify: %w", err)
	}
	oldPin, newPin := pki.Pin(old), pki.Pin(mustParse(newPEM))
	if oldPin != newPin {
		return errors.New("pin changed")
	}
	p := filepath.Join(dir, keys.ClientCert)
	_ = os.Chmod(p, 0o600)
	if err := pki.WriteFileAtomic(p, newPEM, 0o444); err != nil {
		return err
	}
	fmt.Printf("client certificate re-signed: notAfter %s -> %s, pin %s (unchanged)\n",
		old.NotAfter.UTC().Format(time.RFC3339), tpl.NotAfter.UTC().Format(time.RFC3339), newPin)
	return nil
}

func parseKey(p []byte) (crypto.Signer, error) {
	b, _ := pem.Decode(p)
	if b == nil {
		return nil, errors.New("no PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("not a signing key")
	}
	return s, nil
}

func mustParse(p []byte) *x509.Certificate {
	c, err := pki.ParseCert(p)
	if err != nil {
		panic(err)
	}
	return c
}
