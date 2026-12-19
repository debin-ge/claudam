package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"claudam/internal/control/keys"
	"claudam/internal/faults"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// CertCheckInterval is how often certificates are checked (03 §3.6).
var CertCheckInterval = 24 * time.Hour

// RenewBefore is how long before expiry a certificate is renewed (03 §3.6).
const RenewBefore = 30 * 24 * time.Hour

// agentCertDue reports whether an agent certificate expires within
// RenewBefore.
func agentCertDue(a pg.Agent, now time.Time) bool {
	return a.CertNotAfter != nil && a.CertNotAfter.Sub(now) < RenewBefore
}

// clientCertDue reports whether the controller's client certificate
// expires within RenewBefore.
func clientCertDue(certPEM []byte, now time.Time) bool {
	c, err := pki.ParseCert(certPEM)
	if err != nil {
		return false
	}
	return c.NotAfter.Sub(now) < RenewBefore
}

// maintainHostCerts runs the per-host part of 03 §3.6: finish or start an
// agent certificate renewal, then bring the agent's controller pins up to
// date. changed is true when the connection should be rebuilt.
func (s *Syncer) maintainHostCerts(ctx context.Context, host string) (changed bool, err error) {
	l := s.hostLock(host)
	l.Lock()
	defer l.Unlock()
	a, err := s.cfg.DB.GetAgent(ctx, host)
	if err != nil {
		return false, err
	}
	if a.NextCertPin != "" || agentCertDue(a, time.Now()) {
		if err := s.renewAgentCert(ctx, a); err != nil {
			return false, fmt.Errorf("agent certificate renewal: %w", err)
		}
		changed = true
	}
	pinsChanged, err := s.syncControllerPins(ctx, host)
	if err != nil {
		return changed, fmt.Errorf("controller pins: %w", err)
	}
	return changed || pinsChanged, nil
}

// renewAgentCert renews one agent's server certificate. The new pin goes
// into next_cert_spki_fp before the agent installs the certificate, so a
// crash in between still connects (both pins are accepted).
func (s *Syncer) renewAgentCert(ctx context.Context, a pg.Agent) error {
	db := s.cfg.DB
	if a.NextCertPin != "" {
		// An earlier renewal stopped after recording the new pin: the
		// agent has either certificate.
		if done, err := s.finishAgentCert(ctx, a); err != nil || done {
			return err
		}
		if !agentCertDue(a, time.Now()) {
			_, err := db.Pool.Exec(ctx, `UPDATE agents SET next_cert_spki_fp = '' WHERE host = $1`, a.Host)
			return err
		}
	}
	h, err := db.GetHost(ctx, a.Host)
	if err != nil {
		return err
	}
	c, err := s.dial(ctx, a, s.pairFor(a))
	if err != nil {
		return err
	}
	defer c.Close()
	csr, err := c.CSR(ctx)
	if err != nil {
		return err
	}
	certPEM, err := pki.SignCSR(s.cfg.Keys.AgentCA, []byte(csr), keys.AgentLeafSpec(h.Name, h.Address), time.Now())
	if err != nil {
		return err
	}
	cert, err := pki.ParseCert(certPEM)
	if err != nil {
		return err
	}
	next := pki.Pin(cert)
	if _, err := db.Pool.Exec(ctx, `UPDATE agents SET next_cert_spki_fp = $2 WHERE host = $1`, a.Host, next); err != nil {
		return err
	}
	faults.Point("certs:next-recorded")
	if err := c.InstallCertificate(ctx, string(certPEM)); err != nil {
		return err
	}
	faults.Point("certs:installed")
	a.NextCertPin = next
	done, err := s.finishAgentCert(ctx, a)
	if err == nil && !done {
		err = errors.New("the agent does not present the new certificate")
	}
	return err
}

// finishAgentCert connects pinned to the next certificate only; when that
// works the pin replaces the current one.
func (s *Syncer) finishAgentCert(ctx context.Context, a pg.Agent) (bool, error) {
	only := a
	only.CertPin, only.NextCertPin = a.NextCertPin, ""
	c, err := s.dial(ctx, only, s.pairFor(a))
	if err != nil {
		return false, err
	}
	_, err = c.Info(ctx)
	c.Close()
	if err != nil {
		return false, nil // still the old certificate (or offline)
	}
	cert := c.PeerCertificate()
	if cert == nil {
		return false, errors.New("no agent certificate seen")
	}
	if err := s.cfg.DB.SetAgentPin(ctx, a.Host, a.NextCertPin, cert.NotAfter); err != nil {
		return false, err
	}
	h := a.Host
	_ = s.cfg.DB.AddEvent(ctx, &h, resources.LevelInfo, resources.EvCPCertRenewed, resources.KindHostConfig, a.Host,
		"agent certificate renewed", map[string]any{"pin": a.NextCertPin, "notAfter": cert.NotAfter})
	return true, nil
}

// syncControllerPins brings one agent's accepted controller pins to the
// current client certificate while a rotation is unfinished: with the old
// certificate PUT [old, new], then with the new one PUT [new], recording
// each step (03 §3.6).
func (s *Syncer) syncControllerPins(ctx context.Context, host string) (bool, error) {
	k := s.cfg.Keys
	prev := k.PrevClientPair()
	if prev == nil {
		return false, nil
	}
	cur, old := k.ClientPin(), k.PrevClientPin()
	a, err := s.cfg.DB.GetAgent(ctx, host)
	if err != nil {
		return false, err
	}
	if slices.Equal(a.ControllerPins, []string{cur}) {
		return false, nil
	}
	if !slices.Contains(a.ControllerPins, cur) {
		if err := s.putPins(ctx, a, *prev, []string{old, cur}); err != nil {
			return false, err
		}
		faults.Point("certs:pins-both")
	}
	if err := s.putPins(ctx, a, k.ClientPair(), []string{cur}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Syncer) putPins(ctx context.Context, a pg.Agent, pair pki.KeyPair, pins []string) error {
	c, err := s.dial(ctx, a, pair)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetControllerPins(ctx, pins); err != nil {
		return err
	}
	return s.cfg.DB.SetControllerPins(ctx, a.Host, pins)
}

// RotateClientCert replaces the controller's client certificate (03 §3.6).
// Agents whose recorded pins are unknown are recorded as accepting the old
// one first; each host is then moved over by syncControllerPins.
func (s *Syncer) RotateClientCert(ctx context.Context) error {
	s.certMu.Lock()
	defer s.certMu.Unlock()
	return s.rotateClientCert(ctx)
}

func (s *Syncer) rotateClientCert(ctx context.Context) error {
	k := s.cfg.Keys
	if k.PrevClientPair() != nil {
		return errors.New("a client certificate rotation is still unfinished")
	}
	if _, err := s.cfg.DB.Pool.Exec(ctx, `UPDATE agents SET controller_pins = ARRAY[$1] WHERE controller_pins = '{}'`,
		k.ClientPin()); err != nil {
		return err
	}
	next, err := k.IssueClient(time.Now())
	if err != nil {
		return err
	}
	if err := k.RotateClient(next); err != nil {
		return err
	}
	s.cfg.Log.Info("controller client certificate rotated", "pin", k.ClientPin())
	return nil
}

// finishRotation moves every enrolled host to the new client certificate
// and drops the old one once all of them accept only the new one. Offline
// hosts keep the old pins until they come back.
func (s *Syncer) finishRotation(ctx context.Context) error {
	k := s.cfg.Keys
	if k.PrevClientPair() == nil {
		return nil
	}
	hosts, err := s.cfg.DB.ListAgentHosts(ctx)
	if err != nil {
		return err
	}
	cur := k.ClientPin()
	pending := 0
	for _, h := range hosts {
		changed, err := s.maintainPins(ctx, h)
		if err != nil {
			s.cfg.Log.Warn("controller pins not updated", "host", h, "err", err)
		}
		if changed {
			s.restartHost(h)
		}
		a, err := s.cfg.DB.GetAgent(ctx, h)
		if err != nil || !slices.Equal(a.ControllerPins, []string{cur}) {
			pending++
		}
	}
	if pending > 0 {
		return nil
	}
	if err := k.DropPrevClient(); err != nil {
		return err
	}
	s.cfg.Log.Info("controller client certificate rotation finished")
	return nil
}

func (s *Syncer) maintainPins(ctx context.Context, host string) (bool, error) {
	l := s.hostLock(host)
	l.Lock()
	defer l.Unlock()
	return s.syncControllerPins(ctx, host)
}

// clientCertLoop checks the controller's own client certificate at start
// and every CertCheckInterval.
func (s *Syncer) clientCertLoop(ctx context.Context) {
	t := time.NewTicker(CertCheckInterval)
	defer t.Stop()
	for {
		if err := s.CheckClientCert(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Log.Warn("client certificate check failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CheckClientCert starts a rotation when the client certificate expires
// within RenewBefore and pushes an unfinished one forward.
func (s *Syncer) CheckClientCert(ctx context.Context) error {
	s.certMu.Lock()
	defer s.certMu.Unlock()
	k := s.cfg.Keys
	if k.PrevClientPair() == nil {
		if !clientCertDue(k.ClientPair().CertPEM, time.Now()) {
			return nil
		}
		if err := s.rotateClientCert(ctx); err != nil {
			return err
		}
	}
	return s.finishRotation(ctx)
}
