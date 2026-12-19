package pki

import (
	"crypto/tls"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"
)

func handshake(t *testing.T, srvCfg, cliCfg *tls.Config) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		err = c.(*tls.Conn).Handshake()
		if err == nil {
			_, _ = c.Write([]byte("ok"))
		}
		c.Close()
		done <- err
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), cliCfg)
	if err == nil {
		_, err = io.ReadAll(c)
		c.Close()
	}
	serr := <-done
	if err != nil {
		return err
	}
	return serr
}

func TestMutualPinnedTLS(t *testing.T) {
	now := time.Now()
	agentCA, _ := NewCA("claudam agent CA", 24*time.Hour, now)
	controlCA, _ := NewCA("claudam control CA", 24*time.Hour, now)
	otherCA, _ := NewCA("other CA", 24*time.Hour, now)

	keyPEM, csr, err := NewKeyAndCSR("pve01")
	if err != nil {
		t.Fatal(err)
	}
	certPEM, err := SignCSR(agentCA, csr, LeafSpec{CommonName: "pve01", IPs: []net.IP{net.ParseIP("127.0.0.1")}, Validity: time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !KeyMatches(certPEM, keyPEM) || SignedBy(certPEM, agentCA.CertPEM, ServerAuth, now) != nil {
		t.Fatal("issued cert does not match")
	}
	agentPin, _ := PinPEM(certPEM)

	client, _ := IssueLeaf(controlCA, LeafSpec{CommonName: "claudam-control", Usage: ClientAuth, Validity: time.Hour}, now)
	clientPin, _ := PinPEM(client.CertPEM)

	id := &ServerIdentity{}
	if err := id.Set(KeyPair{CertPEM: certPEM, KeyPEM: keyPEM}); err != nil {
		t.Fatal(err)
	}
	pins := []string{clientPin}
	srv, err := ServerConfig(id, controlCA.CertPEM, func() []string { return pins })
	if err != nil {
		t.Fatal(err)
	}
	cli, _ := ClientConfig(client, agentCA.CertPEM, agentPin)
	if err := handshake(t, srv, cli); err != nil {
		t.Fatalf("good handshake failed: %v", err)
	}

	// client cert from another CA
	rogue, _ := IssueLeaf(otherCA, LeafSpec{CommonName: "claudam-control", Usage: ClientAuth, Validity: time.Hour}, now)
	cli2, _ := ClientConfig(rogue, agentCA.CertPEM, agentPin)
	if err := handshake(t, srv, cli2); err == nil {
		t.Fatal("client from another CA accepted")
	}
	// right CA but not pinned
	unpinned, _ := IssueLeaf(controlCA, LeafSpec{CommonName: "claudam-control", Usage: ClientAuth, Validity: time.Hour}, now)
	cli3, _ := ClientConfig(unpinned, agentCA.CertPEM, agentPin)
	if err := handshake(t, srv, cli3); err == nil {
		t.Fatal("unpinned client accepted")
	}
	// agent pin mismatch on the controller side
	cli4, _ := ClientConfig(client, agentCA.CertPEM, "sha256:00")
	if err := handshake(t, srv, cli4); err == nil {
		t.Fatal("wrong agent pin accepted")
	}
	// TLS 1.2 refused
	cli5, _ := ClientConfig(client, agentCA.CertPEM, agentPin)
	cli5.MaxVersion = tls.VersionTLS12
	if err := handshake(t, srv, cli5); err == nil {
		t.Fatal("TLS 1.2 accepted")
	}
	// CSR subject is ignored: only the public key is used
	_, csr2, _ := NewKeyAndCSR("evil-name")
	c2, _ := SignCSR(agentCA, csr2, LeafSpec{CommonName: "pve01", Validity: time.Hour}, now)
	cc, _ := ParseCert(c2)
	if cc.Subject.CommonName != "pve01" {
		t.Fatal("CSR subject leaked into certificate")
	}
}

// resumes reports whether the client resumed a session, after the same
// exchange as handshake.
func resumes(t *testing.T, srvCfg, cliCfg *tls.Config) (bool, error) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		err = c.(*tls.Conn).Handshake()
		if err == nil {
			_, _ = c.Write([]byte("ok"))
		}
		c.Close()
		done <- err
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), cliCfg)
	resumed := false
	if err == nil {
		_, err = io.ReadAll(c)
		resumed = c.ConnectionState().DidResume
		c.Close()
	}
	serr := <-done
	if err != nil {
		return resumed, err
	}
	return resumed, serr
}

// A pin removed on either side also stops a session resumed with a ticket
// issued while the pin was still there (01 §11.3).
func TestPinCheckedOnResumedSessions(t *testing.T) {
	now := time.Now()
	agentCA, _ := NewCA("claudam agent CA", 24*time.Hour, now)
	controlCA, _ := NewCA("claudam control CA", 24*time.Hour, now)
	agent, _ := IssueLeaf(agentCA, LeafSpec{CommonName: "pve01", IPs: []net.IP{net.ParseIP("127.0.0.1")}, Validity: time.Hour}, now)
	agentPin, _ := PinPEM(agent.CertPEM)
	client, _ := IssueLeaf(controlCA, LeafSpec{CommonName: "claudam-control", Usage: ClientAuth, Validity: time.Hour}, now)
	clientPin, _ := PinPEM(client.CertPEM)

	id := &ServerIdentity{}
	if err := id.Set(agent); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	pins := []string{clientPin}
	srv, err := ServerConfig(id, controlCA.CertPEM, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(pins)
	})
	if err != nil {
		t.Fatal(err)
	}
	cli, _ := ClientConfig(client, agentCA.CertPEM, agentPin)
	cli.ClientSessionCache = tls.NewLRUClientSessionCache(4)

	if _, err := resumes(t, srv, cli); err != nil {
		t.Fatalf("first handshake: %v", err)
	}
	resumed, err := resumes(t, srv, cli)
	if err != nil || !resumed {
		t.Fatalf("second handshake: resumed=%v err=%v; want a resumed session", resumed, err)
	}

	// The agent drops the controller's pin: the cached ticket must not get in.
	mu.Lock()
	pins = nil
	mu.Unlock()
	if resumed, err := resumes(t, srv, cli); err == nil {
		t.Fatalf("unpinned client accepted (resumed=%v)", resumed)
	}

	// The controller's side: a new pin list on a config sharing the cache.
	mu.Lock()
	pins = []string{clientPin}
	mu.Unlock()
	cache := tls.NewLRUClientSessionCache(4)
	good, _ := ClientConfig(client, agentCA.CertPEM, agentPin)
	good.ClientSessionCache = cache
	if _, err := resumes(t, srv, good); err != nil {
		t.Fatalf("handshake for a ticket: %v", err)
	}
	moved, _ := ClientConfig(client, agentCA.CertPEM, "sha256:00")
	moved.ClientSessionCache = cache
	if resumed, err := resumes(t, srv, moved); err == nil {
		t.Fatalf("agent with an unpinned key accepted (resumed=%v)", resumed)
	}
}
