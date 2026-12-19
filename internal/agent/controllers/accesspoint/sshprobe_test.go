package accesspoint

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"

	"golang.org/x/crypto/ssh"
)

// sshServer accepts one connection and runs the server side of the
// handshake with the given host key; no user can authenticate.
func sshServer(t *testing.T, key any) string {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		t.Error("the probe tried to authenticate")
		return nil, ssh.ErrNoAuth
	}}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _, _, _ = ssh.NewServerConn(c, cfg)
	}()
	return l.Addr().String()
}

// The default probe reads the ed25519 host key and never authenticates
// (04 §14.7 SSHReachable).
func TestProbeHostKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := ssh.NewPublicKey(pub)
	addr := sshServer(t, priv)
	fp, err := probeHostKey(context.Background(), addr)
	if err != nil || fp != ssh.FingerprintSHA256(sp) {
		t.Fatalf("fingerprint %q %v, want %q", fp, err, ssh.FingerprintSHA256(sp))
	}
	// A server without an ed25519 host key: no fingerprint.
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if fp, err := probeHostKey(context.Background(), sshServer(t, ek)); err == nil || fp != "" {
		t.Fatalf("ecdsa server: %q %v", fp, err)
	}
	// Nothing listening.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	gone := l.Addr().String()
	_ = l.Close()
	if _, err := probeHostKey(context.Background(), gone); err == nil {
		t.Fatal("probe of a closed port passed")
	}
}
