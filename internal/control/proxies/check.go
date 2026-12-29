package proxies

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/core"
	"claudam/internal/guest/gwapi"
	"claudam/internal/socks5"
	"claudam/internal/store/pg"
)

// CheckResult is a point-in-time operator measurement. It never changes
// the gateway's verification, even for an Assigned proxy.
type CheckResult struct {
	OK          bool        `json:"ok"`
	HandshakeMS int64       `json:"handshakeMs"`
	Reason      string      `json:"reason,omitempty"`
	Targets     []ExitCheck `json:"targets,omitempty"`
	EgressIP    string      `json:"egressIP,omitempty"`
}

type ExitCheck struct {
	Target   string `json:"target"`
	MS       int64  `json:"ms"`
	EgressIP string `json:"egressIP,omitempty"`
}

// A single snapshot keeps credentials paired with their destination. No
// row locks (which would hide Free proxies from Take) or pool connections
// are held during network I/O.
func Check(ctx context.Context, db *pg.DB, v *vault.Vault, id int64, quality bool) (CheckResult, error) {
	var p Proxy
	var ct, nonce []byte
	var kid string
	err := db.Pool.QueryRow(ctx, `SELECT host(address), port, username, password_ct, password_nonce, key_id
		FROM proxies WHERE id = $1`, id).Scan(&p.Address, &p.Port, &p.Username, &ct, &nonce, &kid)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckResult{}, pg.ErrNotFound
	}
	if err != nil {
		return CheckResult{}, err
	}
	ip, err := netip.ParseAddr(p.Address)
	if err != nil || !core.IsPublicUnicast(ip) {
		return CheckResult{}, invalidField("address", "address must be a public IPv4 address")
	}
	password, err := openPassword(v, id, ct, nonce, kid)
	if err != nil {
		return CheckResult{}, err
	}
	client := socks5.New(p.Endpoint(), p.Username, password, 5*time.Second)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return probe(ctx, client, quality, socks5.EgressTargets()), nil
}

func probe(ctx context.Context, client *socks5.Client, quality bool, targets [2]string) CheckResult {
	start := time.Now()
	conn, err := client.Handshake(ctx)
	r := CheckResult{HandshakeMS: time.Since(start).Milliseconds()}
	if err != nil {
		switch socks5.Kind(err) {
		case socks5.Dial:
			r.Reason = gwapi.VerdictProxyUnreachable
		case socks5.Auth:
			r.Reason = gwapi.VerdictProxyAuthFailed
		default:
			r.Reason = gwapi.VerdictInconclusive
		}
		return r
	}
	conn.Close()
	if !quality {
		r.OK = true
		return r
	}
	for _, target := range targets {
		start := time.Now()
		ip, err := client.FetchIP(ctx, target)
		c := ExitCheck{Target: target, MS: time.Since(start).Milliseconds()}
		if addr, parseErr := netip.ParseAddr(ip); err == nil && parseErr == nil && core.IsPublicUnicast(addr) {
			c.EgressIP = ip
		}
		r.Targets = append(r.Targets, c)
	}
	a, b := r.Targets[0].EgressIP, r.Targets[1].EgressIP
	if a != "" && a == b {
		r.OK, r.EgressIP = true, a
	} else {
		r.Reason = gwapi.VerdictInconclusive
	}
	return r
}
