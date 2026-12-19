package fwconfirm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/enroll"
	"claudam/internal/store/pg"
)

// NetProbes are the real external checks (03 §3.3): every probe dials a
// new TCP connection with a 10-second timeout.
type NetProbes struct {
	// Client returns a new agent client for the host (a new transport, so
	// a new connection).
	Client    func(ctx context.Context, host string) (*agentclient.Client, error)
	SSHSigner ssh.Signer
	Timeout   time.Duration
}

func (p *NetProbes) timeout() time.Duration {
	if p.Timeout <= 0 {
		return 10 * time.Second
	}
	return p.Timeout
}

// Transaction implements Probes.
func (p *NetProbes) Transaction(ctx context.Context, h pg.Host) (TxInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	c, err := p.Client(ctx, h.Name)
	if err != nil {
		return TxInfo{}, err
	}
	defer c.Close()
	raw, err := c.FirewallTransaction(ctx)
	if err != nil {
		return TxInfo{}, err
	}
	var tx TxInfo
	err = json.Unmarshal(raw, &tx)
	return tx, err
}

// PVECert implements Probes.
func (p *NetProbes) PVECert(ctx context.Context, h pg.Host) (string, error) {
	return enroll.ReadPVEFingerprint(ctx, net.JoinHostPort(h.Address, "8006"), p.timeout())
}

// SSH implements Probes.
func (p *NetProbes) SSH(ctx context.Context, h pg.Host) error {
	if p.SSHSigner == nil {
		return errors.New("no SSH key")
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	r, err := enroll.Dial(ctx, net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort)), ssh.PublicKeys(p.SSHSigner), h.SSHHostKeyFPs, p.timeout())
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = r.Run(ctx, "true", nil)
	return err
}

// Canary implements Probes: reachable means the port answered with
// "claudam-canary <node>".
func (p *NetProbes) Canary(ctx context.Context, h pg.Host, port int) (bool, error) {
	return DialCanary(ctx, net.JoinHostPort(h.Address, strconv.Itoa(port)), h.Name, p.timeout())
}

// DialCanary connects to a canary listener and checks its greeting.
func DialCanary(ctx context.Context, addr, node string, timeout time.Duration) (bool, error) {
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, nil
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false, nil
	}
	// Agents of schema revision 3 and below greet with the name from
	// before the rename to claudam (08 rule 3.5).
	l := strings.TrimSpace(line)
	return l == "claudam-canary "+node || l == "cc-canary "+node, nil
}

// PGStore adapts the control-plane database to Store.
type PGStore struct{ DB *pg.DB }

// GetHost implements Store.
func (s PGStore) GetHost(ctx context.Context, name string) (pg.Host, error) {
	return s.DB.GetHost(ctx, name)
}

// GetResource implements Store.
func (s PGStore) GetResource(ctx context.Context, host, kind, name string) (pg.Resource, error) {
	return s.DB.GetResource(ctx, host, kind, name)
}

// GetStatus implements Store.
func (s PGStore) GetStatus(ctx context.Context, host, kind, name string) (pg.ResourceStatus, error) {
	return s.DB.GetStatus(ctx, host, kind, name)
}

// GetAction implements Store.
func (s PGStore) GetAction(ctx context.Context, id string) (pg.Action, json.RawMessage, error) {
	return s.DB.GetAction(ctx, id)
}

// InsertAction implements Store.
func (s PGStore) InsertAction(ctx context.Context, a pg.Action) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error { return pg.InsertAction(ctx, tx, a, nil) })
}

// AddEvent implements Store.
func (s PGStore) AddEvent(ctx context.Context, host *string, level, code, kind, name, msg string, details any) error {
	return s.DB.AddEvent(ctx, host, level, code, kind, name, msg, details)
}
