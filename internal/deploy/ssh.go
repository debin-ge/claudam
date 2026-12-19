package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Remote runs scripts on the host and opens connections from it.
type Remote interface {
	// Run runs script with sh semantics as root; stdin may be nil.
	Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error
	// DialContext opens a TCP connection from the host (an SSH port
	// forward, as `ssh -L` does).
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	Close() error
}

// HostKeyError is a host that presented another host key than SSH_HOST_KEY.
type HostKeyError struct{ Seen string }

func (e *HostKeyError) Error() string {
	return fmt.Sprintf("the host presented SSH host key %s, not SSH_HOST_KEY: not connecting", e.Seen)
}

// ExitError is a remote script that ran and failed.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("exit status %d: %s", e.Code, msg)
}

type sshRemote struct{ c *ssh.Client }

// DialSSH logs in as root at addr with the private key in keyFile; the
// host key must have the fingerprint hostKey.
func DialSSH(ctx context.Context, addr, keyFile, hostKey string) (Remote, error) {
	pem, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("SSH_KEY: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		return nil, errors.New("SSH_KEY is not an unencrypted OpenSSH private key")
	}
	cfg := &ssh.ClientConfig{
		User:    "root",
		Auth:    []ssh.AuthMethod{ssh.PublicKeys(signer)},
		Timeout: 20 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if fp := ssh.FingerprintSHA256(key); fp != hostKey {
				return &HostKeyError{Seen: fp}
			}
			return nil
		},
	}
	d := net.Dialer{Timeout: cfg.Timeout, KeepAlive: 30 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	_ = nc.SetDeadline(time.Now().Add(cfg.Timeout))
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		_ = nc.Close()
		var hk *HostKeyError
		if errors.As(err, &hk) {
			return nil, hk
		}
		return nil, fmt.Errorf("SSH to %s: %w", addr, err)
	}
	_ = nc.SetDeadline(time.Time{})
	return &sshRemote{c: ssh.NewClient(cc, chans, reqs)}, nil
}

func (r *sshRemote) Close() error { return r.c.Close() }

func (r *sshRemote) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return r.c.DialContext(ctx, network, addr)
}

// Run sends script as the command: sshd hands it to root's shell with -c.
// The script is never secret; secrets come on stdin.
func (r *sshRemote) Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error {
	s, err := r.c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	s.Stdin, s.Stdout = stdin, stdout
	var errb bytes.Buffer
	s.Stderr = io.MultiWriter(&errb, stderr)
	done := make(chan error, 1)
	go func() { done <- s.Run(script) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = s.Signal(ssh.SIGTERM)
		_ = s.Close()
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Code: ee.ExitStatus(), Stderr: lastLines(errb.String(), 6)}
	}
	var me *ssh.ExitMissingError
	if errors.As(err, &me) {
		return &ExitError{Code: -1, Stderr: "the connection ended before the script finished"}
	}
	return err
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, l := range lines {
		if len(l) > 400 {
			lines[i] = l[:400] + "…"
		}
	}
	return strings.Join(lines, "\n")
}

// sshAddr is HOST:SSH_PORT.
func (c Config) sshAddr() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.SSHPort)) }
