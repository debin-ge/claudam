package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"claudam/internal/agent/config"
	"claudam/internal/pki"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// PKICSR implements POST /v1/pki/csr: a new key is generated next to the
// active one and not used until a matching certificate is installed.
func (a *Agent) PKICSR(ctx context.Context) (string, error) {
	keyPEM, csrPEM, err := pki.NewKeyAndCSR(a.opt.Identity.Node)
	if err != nil {
		return "", err
	}
	if err := pki.WriteFileAtomic(a.opt.Paths.TLSKeyNext(), keyPEM, 0o600); err != nil {
		return "", err
	}
	return string(csrPEM), nil
}

// PKICertificate implements PUT /v1/pki/certificate. The certificate must
// match the pending key and be issued by the agent CA. Installation order:
// certificate staged as agent.crt.new → key renamed into place → certificate
// renamed into place; LoadServerIdentity finishes an interrupted sequence.
func (a *Agent) PKICertificate(ctx context.Context, certPEM string) error {
	p := a.opt.Paths
	key, err := os.ReadFile(p.TLSKeyNext())
	if err != nil {
		return resources.Errf(resources.CodeSchemaInvalidValue, "no pending key; request a CSR first").WithDetail("field", "certificate")
	}
	cert := []byte(certPEM)
	if !pki.KeyMatches(cert, key) {
		return resources.Errf(resources.CodeSchemaInvalidValue, "certificate does not match the pending key").WithDetail("field", "certificate")
	}
	ca, err := os.ReadFile(p.AgentCA())
	if err != nil {
		return err
	}
	if err := pki.SignedBy(cert, ca, pki.ServerAuth, a.clock.Now()); err != nil {
		return resources.Errf(resources.CodeSchemaInvalidValue, "certificate is not a valid agent certificate: %v", err).WithDetail("field", "certificate")
	}
	if err := pki.WriteFileAtomic(p.TLSCert()+".new", cert, 0o644); err != nil {
		return err
	}
	if err := os.Rename(p.TLSKeyNext(), p.TLSKey()); err != nil {
		return err
	}
	if err := os.Rename(p.TLSCert()+".new", p.TLSCert()); err != nil {
		return err
	}
	if err := a.serverID.Set(pki.KeyPair{CertPEM: cert, KeyPEM: key}); err != nil {
		return err
	}
	a.log.Info("agent certificate replaced")
	return nil
}

// PKIControllerPins implements PUT /v1/pki/controller-pins.
func (a *Agent) PKIControllerPins(ctx context.Context, pins []string, currentPin string) error {
	if len(pins) < 1 || len(pins) > 2 {
		return resources.Errf(resources.CodeSchemaInvalidValue, "pins must hold 1 or 2 entries").WithDetail("field", "pins")
	}
	found := false
	for _, p := range pins {
		if !strings.HasPrefix(p, "sha256:") || len(p) != len("sha256:")+64 {
			return resources.Errf(resources.CodeSchemaInvalidValue, "pin %q is malformed", p).WithDetail("field", "pins")
		}
		if p == currentPin {
			found = true
		}
	}
	if !found {
		return resources.Errf(resources.CodeSchemaInvalidValue, "pins must include the certificate of this connection").WithDetail("field", "pins")
	}
	return a.ctl.Update(func(c *config.Controller) error {
		c.Pins = append([]string(nil), pins...)
		return nil
	})
}

// Takeover implements POST /v1/controller/takeover (01 §7.1): the id must
// equal the registered one; the epoch must be greater than any seen.
// ControllerRejected implements server.Backend: a write refused by
// invariant 13 is recorded once per controller id and epoch while this
// process runs (02 §8), so a stale controller retrying does not flood the
// event log.
func (a *Agent) ControllerRejected(ctx context.Context, code, controllerID string, epoch int64, endpoint string) {
	const maxID, maxSeen = 64, 256
	if len(controllerID) > maxID {
		controllerID = strings.ToValidUTF8(controllerID[:maxID], "")
	}
	ev := resources.EvControllerStaleRejected
	if code == resources.CodeUnknownController {
		ev = resources.EvControllerUnknownRejected
	}
	key := fmt.Sprintf("%s\x00%s\x00%d", code, controllerID, epoch)
	a.rejectedMu.Lock()
	if a.rejected == nil {
		a.rejected = map[string]bool{}
	}
	if a.rejected[key] || len(a.rejected) >= maxSeen {
		a.rejectedMu.Unlock()
		return
	}
	a.rejected[key] = true
	a.rejectedMu.Unlock()
	a.Engine.Event(ctx, ev, "", "", "write request refused: "+code, map[string]any{
		"controllerId": controllerID, "epoch": epoch, "registeredEpoch": a.Controller().MaxEpoch, "endpoint": endpoint})
}

func (a *Agent) Takeover(ctx context.Context, controllerID string, epoch int64, reason string) (any, error) {
	cur := a.ctl.Get()
	if controllerID != cur.ControllerID {
		return nil, resources.Errf(resources.CodeUnknownController, "controller %q is not registered", controllerID)
	}
	if epoch < cur.Epoch {
		return nil, resources.Errf(resources.CodeStaleController, "epoch %d is older than %d", epoch, cur.Epoch).WithDetail("epoch", cur.Epoch)
	}
	if epoch > cur.Epoch {
		if err := a.ctl.Update(func(c *config.Controller) error {
			if epoch <= c.Epoch {
				return errors.New("epoch moved concurrently")
			}
			c.Epoch = epoch
			return nil
		}); err != nil {
			return nil, err
		}
		if len(reason) > 256 {
			reason = reason[:256]
		}
		_ = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			return reconcile.AppendEvent(tx, resources.EvControllerTakeover, "", "", "control plane took over", map[string]any{"epoch": epoch, "previousEpoch": cur.Epoch, "reason": reason})
		})
	}
	// Repeating a takeover with the same epoch is allowed and returns the
	// manifest again (takeover is idempotent on the control plane side).
	return a.Manifest(ctx)
}
