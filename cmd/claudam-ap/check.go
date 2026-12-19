package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"claudam/internal/guest/apapi"
)

// readRelay reads /etc/claudam-ap/relay/<id>: "<address> <port>".
func readRelay(e *env, id string) (netip.AddrPort, error) {
	b, err := os.ReadFile(e.abs(filesOf(id).relay))
	if err != nil {
		return netip.AddrPort{}, errors.New("the account has no relay file")
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return netip.AddrPort{}, errors.New("the relay file is malformed")
	}
	a, err1 := netip.ParseAddr(f[0])
	p, err2 := strconv.Atoi(f[1])
	if err1 != nil || !a.Is4() || err2 != nil || p < 1 || p > 65535 {
		return netip.AddrPort{}, errors.New("the relay file is malformed")
	}
	return netip.AddrPortFrom(a, uint16(p)), nil
}

// readKnown reads /etc/claudam-ap/known/<id>: "claudam-work ssh-ed25519 <base64>".
func readKnown(e *env, id string) (ssh.PublicKey, error) {
	b, err := os.ReadFile(e.abs(filesOf(id).known))
	if err != nil {
		return nil, errors.New("the account has no known host key")
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "claudam-work ")
	if !ok {
		return nil, errors.New("the known host key file is malformed")
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(rest))
	if err != nil || k.Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("the known host key file is malformed")
	}
	return k, nil
}

var errGotKey = errors.New("host key read")

// check is `claudam-ap check` (04 §14.8): connect to the account's relay, do
// only the key exchange (ssh-ed25519 only), compare the host key and hang
// up. No authentication, no login.
func check(ctx context.Context, e *env, stdin io.Reader) (apapi.CheckOutput, int) {
	start := e.now()
	out := apapi.CheckOutput{Schema: apapi.Schema}
	var in apapi.TenantInput
	if code, msg := decodeInput(stdin, &in); code != apapi.ExitOK {
		out.Error = msg
		return out, code
	}
	if err := apapi.ValidateTenantInput(&in); err != nil {
		out.Tenant, out.Error = tenantOf(in.Tenant), err.Error()
		return out, apapi.ExitInvalid
	}
	id := in.Tenant
	out.Tenant = id
	if _, ok := readAccount(e, id); !ok {
		out.Error = "no such account"
		return out, apapi.ExitInvalid
	}
	relay, err := readRelay(e, id)
	if err != nil {
		out.Error = err.Error()
		return out, apapi.ExitInternal
	}
	want, err := readKnown(e, id)
	if err != nil {
		out.Error = err.Error()
		return out, apapi.ExitInternal
	}

	ctx, cancel := context.WithTimeout(ctx, e.checkTimeout)
	defer cancel()
	got, err := relayHostKey(ctx, e, relay)
	out.DurationMs = e.now().Sub(start).Milliseconds()
	if got == nil {
		out.Result = apapi.CheckRelayUnreachable
		out.Error = clean(err.Error())
		return out, apapi.ExitOK
	}
	out.HostKeyFingerprint = ssh.FingerprintSHA256(got)
	if bytes.Equal(got.Marshal(), want.Marshal()) {
		out.Result = apapi.CheckPass
	} else {
		out.Result = apapi.CheckHostKeyMismatch
	}
	return out, apapi.ExitOK
}

// relayHostKey connects and returns the host key the far side presents,
// nil when none was read within the context's time.
func relayHostKey(ctx context.Context, e *env, relay netip.AddrPort) (ssh.PublicKey, error) {
	conn, err := e.dial(ctx, "tcp", relay.String())
	if err != nil {
		return nil, fmt.Errorf("connecting to the relay failed: %w", err)
	}
	defer conn.Close()
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	// Close the connection when the context ends, so a silent peer cannot
	// hold the handshake past the deadline.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var got ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User:              "claudam-ap-check",
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			got = k
			return errGotKey
		},
	}
	_, _, _, err = ssh.NewClientConn(conn, relay.String(), cfg)
	if got != nil {
		return got, nil
	}
	if err == nil {
		err = errors.New("no host key")
	}
	return nil, fmt.Errorf("no SSH host key from the relay: %w", err)
}
