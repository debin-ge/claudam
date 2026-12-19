package enroll

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// FingerprintError is a host presenting a key or certificate other than
// the one submitted.
type FingerprintError struct {
	What string // "ssh" or "pve"
	Seen string
}

func (e *FingerprintError) Error() string {
	return fmt.Sprintf("%s fingerprint mismatch: the host presented %s", e.What, e.Seen)
}

var (
	sshFPRe = regexp.MustCompile(`SHA256:[A-Za-z0-9+/]{43}`)
	pveFPRe = regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`)
)

// NormalizeSSHFingerprint accepts "SHA256:…" or a whole `ssh-keygen -lf`
// line.
func NormalizeSSHFingerprint(s string) (string, error) {
	m := sshFPRe.FindString(s)
	if m == "" {
		return "", fmt.Errorf("not an SSH SHA256 fingerprint: %q", s)
	}
	return m, nil
}

// NormalizePVEFingerprint accepts "AA:BB:…" or openssl's
// "sha256 Fingerprint=AA:BB:…".
func NormalizePVEFingerprint(s string) (string, error) {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "="); i >= 0 {
		s = s[i+1:]
	}
	s = strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	if !pveFPRe.MatchString(s) {
		return "", fmt.Errorf("not a SHA-256 certificate fingerprint: %q", s)
	}
	return s, nil
}

// CertFingerprint is the colon-hex SHA-256 of a DER certificate.
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

var errStop = errors.New("stop after host key")

// ReadSSHFingerprint connects and returns the host key fingerprint without
// authenticating.
func ReadSSHFingerprint(ctx context.Context, addr string, timeout time.Duration) (string, error) {
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	var fp string
	cfg := &ssh.ClientConfig{User: "root", Timeout: timeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp = ssh.FingerprintSHA256(key)
			return errStop
		}}
	_, _, _, err = ssh.NewClientConn(c, addr, cfg)
	if fp != "" {
		return fp, nil
	}
	return "", fmt.Errorf("reading the SSH host key: %w", err)
}

// ReadPVEFingerprint reads the certificate fingerprint of PVE's 8006. The
// TLS handshake is only used to read the certificate; nothing is sent.
func ReadPVEFingerprint(ctx context.Context, addr string, timeout time.Duration) (string, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: timeout}, Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // compared below
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	certs := c.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("no certificate presented")
	}
	return CertFingerprint(certs[0].Raw), nil
}

// Remote is an SSH connection to a host as root.
type Remote struct {
	c *ssh.Client
}

// RemoteError is a remote command that ran and failed. Cmd is one of the
// enroller's fixed command strings; stdin is never included.
type RemoteError struct {
	Cmd    string
	Code   int
	Stderr string
}

func (e *RemoteError) Error() string {
	return fmt.Sprintf("remote command failed (%d): %s: %s", e.Code, firstLine(e.Cmd), strings.TrimSpace(e.Stderr))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// AuthError is a failed login.
type AuthError struct{ Err error }

func (e *AuthError) Error() string { return "SSH login failed: " + e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// Dial logs in as root. The host key must be one of fps.
func Dial(ctx context.Context, addr string, auth ssh.AuthMethod, fps []string, timeout time.Duration) (*Remote, error) {
	d := net.Dialer{Timeout: timeout}
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	_ = nc.SetDeadline(time.Now().Add(timeout))
	cfg := &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{auth}, Timeout: timeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if fp := ssh.FingerprintSHA256(key); !slices.Contains(fps, fp) {
				return &FingerprintError{What: "ssh", Seen: fp}
			}
			return nil
		}}
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		_ = nc.Close()
		var fe *FingerprintError
		if errors.As(err, &fe) {
			return nil, fe
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, &AuthError{Err: errors.New("unable to authenticate")}
		}
		return nil, err
	}
	_ = nc.SetDeadline(time.Time{})
	return &Remote{c: ssh.NewClient(cc, chans, reqs)}, nil
}

// Close ends the connection.
func (r *Remote) Close() error { return r.c.Close() }

// Run executes one command with optional stdin.
func (r *Remote) Run(ctx context.Context, cmd string, stdin []byte) ([]byte, error) {
	s, err := r.c.NewSession()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	if stdin != nil {
		s.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	s.Stdout, s.Stderr = &out, &errb
	done := make(chan error, 1)
	go func() { done <- s.Run(cmd) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = r.c.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			se := errb.String()
			if len(se) > 2048 {
				se = se[:2048]
			}
			return out.Bytes(), &RemoteError{Cmd: cmd, Code: ee.ExitStatus(), Stderr: se}
		}
		return nil, err
	}
	return out.Bytes(), nil
}
