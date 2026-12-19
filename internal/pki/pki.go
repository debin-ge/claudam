// Package pki implements the two CAs, CSR signing, SPKI pinning and the TLS
// configurations of both ends (01 §11.3, 03 §1.1, §2.8).
//
// Two CAs exist: the agent CA signs agent server certificates; the control
// CA signs only the controller's client certificate. Each side additionally
// pins the peer's public key (SHA-256 of SubjectPublicKeyInfo).
package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"slices"
	"sync"
	"time"
)

// KeyPair is a PEM certificate and key.
type KeyPair struct {
	CertPEM []byte
	KeyPEM  []byte
}

// Usage selects the extended key usage of a leaf certificate.
type Usage int

const (
	ServerAuth Usage = iota
	ClientAuth
)

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func encodeKey(k crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

// NewCA creates a self-signed CA.
func NewCA(cn string, validity time.Duration, now time.Time) (KeyPair, error) {
	k, err := newKey()
	if err != nil {
		return KeyPair{}, err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: cn},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(validity),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, k.Public(), k)
	if err != nil {
		return KeyPair{}, err
	}
	kp, err := encodeKey(k)
	return KeyPair{CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), KeyPEM: kp}, err
}

// NewKeyAndCSR generates a private key and a CSR for cn.
func NewKeyAndCSR(cn string) (keyPEM, csrPEM []byte, err error) {
	k, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, k)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err = encodeKey(k)
	return keyPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), err
}

// CSRFromKey builds a CSR for an existing PEM private key (init reuses a
// key it generated earlier).
func CSRFromKey(keyPEM []byte, cn string) ([]byte, error) {
	b, _ := pem.Decode(keyPEM)
	if b == nil {
		return nil, errors.New("pki: key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	signer, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("pki: key cannot sign")
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, signer)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// LeafSpec is what the signer puts into a certificate. Nothing but the
// public key is taken from the request.
type LeafSpec struct {
	CommonName string
	DNSNames   []string
	IPs        []net.IP
	Usage      Usage
	Validity   time.Duration
}

// SignCSR signs the public key of csrPEM with ca.
func SignCSR(ca KeyPair, csrPEM []byte, spec LeafSpec, now time.Time) ([]byte, error) {
	b, _ := pem.Decode(csrPEM)
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		return nil, errors.New("pki: not a PEM certificate request")
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("pki: CSR signature: %w", err)
	}
	return signPublicKey(ca, csr.PublicKey, spec, now)
}

func signPublicKey(ca KeyPair, pub any, spec LeafSpec, now time.Time) ([]byte, error) {
	caCert, caKey, err := parsePair(ca)
	if err != nil {
		return nil, err
	}
	eku := x509.ExtKeyUsageServerAuth
	if spec.Usage == ClientAuth {
		eku = x509.ExtKeyUsageClientAuth
	}
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: spec.CommonName},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(spec.Validity),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{eku},
		DNSNames: spec.DNSNames, IPAddresses: spec.IPs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, pub, caKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// IssueLeaf generates a key and signs it directly (controller client cert).
func IssueLeaf(ca KeyPair, spec LeafSpec, now time.Time) (KeyPair, error) {
	k, err := newKey()
	if err != nil {
		return KeyPair{}, err
	}
	certPEM, err := signPublicKey(ca, k.Public(), spec, now)
	if err != nil {
		return KeyPair{}, err
	}
	kp, err := encodeKey(k)
	return KeyPair{CertPEM: certPEM, KeyPEM: kp}, err
}

func parsePair(kp KeyPair) (*x509.Certificate, crypto.Signer, error) {
	c, err := ParseCert(kp.CertPEM)
	if err != nil {
		return nil, nil, err
	}
	kb, _ := pem.Decode(kp.KeyPEM)
	if kb == nil {
		return nil, nil, errors.New("pki: bad key PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, nil, errors.New("pki: key is not a signer")
	}
	return c, s, nil
}

// ParseCert parses the first certificate of a PEM block.
func ParseCert(p []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(p)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("pki: not a PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

// Pin returns "sha256:<hex>" of the certificate's SubjectPublicKeyInfo.
func Pin(c *x509.Certificate) string {
	s := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256:" + hex.EncodeToString(s[:])
}

// PinPEM returns the pin of a PEM certificate.
func PinPEM(p []byte) (string, error) {
	c, err := ParseCert(p)
	if err != nil {
		return "", err
	}
	return Pin(c), nil
}

// KeyMatches reports whether certPEM's public key belongs to keyPEM.
func KeyMatches(certPEM, keyPEM []byte) bool {
	_, err := tls.X509KeyPair(certPEM, keyPEM)
	return err == nil
}

// SignedBy verifies certPEM chains to caPEM (no hostname check).
func SignedBy(certPEM, caPEM []byte, usage Usage, now time.Time) error {
	c, err := ParseCert(certPEM)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return errors.New("pki: bad CA PEM")
	}
	eku := x509.ExtKeyUsageServerAuth
	if usage == ClientAuth {
		eku = x509.ExtKeyUsageClientAuth
	}
	_, err = c.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{eku}})
	return err
}

// ---------- TLS ----------

// ServerIdentity holds the agent's current certificate; it can be swapped
// at runtime after renewal (new connections use the new one).
type ServerIdentity struct {
	mu   sync.RWMutex
	cert *tls.Certificate
}

// Set installs a certificate.
func (s *ServerIdentity) Set(kp KeyPair) error {
	c, err := tls.X509KeyPair(kp.CertPEM, kp.KeyPEM)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cert = &c
	s.mu.Unlock()
	return nil
}

func (s *ServerIdentity) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cert == nil {
		return nil, errors.New("no server certificate")
	}
	return s.cert, nil
}

// ServerConfig is the agent's TLS config: TLS 1.3 only, client certificate
// required and signed by the control CA, and its public key pinned.
func ServerConfig(id *ServerIdentity, controlCAPEM []byte, pins func() []string) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(controlCAPEM) {
		return nil, errors.New("pki: bad control CA")
	}
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: id.get,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      pool,
		// VerifyConnection runs on every connection, resumed ones included;
		// VerifyPeerCertificate does not run on a resumed session, so a pin
		// removed after a session ticket was issued would still let that
		// ticket in (01 §11.3). On a full handshake the chain is verified
		// first (ClientAuth); a resumed session carries the certificate it
		// was verified with.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("pki: no client certificate")
			}
			if !slices.Contains(pins(), Pin(cs.PeerCertificates[0])) {
				return errors.New("pki: client certificate is not pinned")
			}
			return nil
		},
	}, nil
}

// ClientConfig is the controller's TLS config towards one agent: its own
// client certificate, the agent CA, and the agent key pinned. During a
// certificate renewal two pins are accepted (03 §3.6); empty pins are
// ignored, and no pin at all accepts any key the agent CA signed.
func ClientConfig(client KeyPair, agentCAPEM []byte, agentPins ...string) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(client.CertPEM, client.KeyPEM)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(agentCAPEM) {
		return nil, errors.New("pki: bad agent CA")
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// Hostname verification is replaced by chain + pin verification:
		// the agent may be reached by IP, loopback or through a proxy.
		InsecureSkipVerify: true,
		// On every connection, resumed ones included (see ServerConfig).
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("pki: no server certificate")
			}
			leaf := cs.PeerCertificates[0]
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter,
				KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
				return fmt.Errorf("pki: agent certificate: %w", err)
			}
			got, want := Pin(leaf), false
			for _, p := range agentPins {
				if p == "" {
					continue
				}
				if p == got {
					return nil
				}
				want = true
			}
			if want {
				return errors.New("pki: agent certificate is not the pinned one")
			}
			return nil
		},
	}, nil
}

// WriteFileAtomic writes data to path via a temp file and rename.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ParseEd25519Public parses a PKIX ed25519 public key (release.pub).
func ParseEd25519Public(der []byte) (ed25519.PublicKey, error) {
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	pk, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("not an ed25519 public key")
	}
	return pk, nil
}
