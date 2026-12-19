package accesspoint

import (
	"errors"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// errGotKey stops the handshake once the host key is in hand.
var errGotKey = errors.New("host key received")

// keyExchange runs the SSH key exchange on conn, accepting only
// ssh-ed25519, and returns the SHA256 fingerprint of the host key. It
// never authenticates: the handshake is abandoned in the host key callback
// (04 §14.7 SSHReachable).
func keyExchange(conn net.Conn, addr string) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var fp string
	cfg := &ssh.ClientConfig{
		User:              "claudam-probe",
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if key.Type() == ssh.KeyAlgoED25519 {
				fp = ssh.FingerprintSHA256(key)
			}
			return errGotKey
		},
		Timeout: 10 * time.Second,
	}
	_, _, _, err := ssh.NewClientConn(conn, addr, cfg)
	if fp != "" {
		return fp, nil
	}
	if err == nil {
		err = errors.New("no ed25519 host key")
	}
	return "", err
}
