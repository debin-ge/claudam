package tenant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"claudam/internal/agent/invariants"
	"claudam/internal/agent/vmfw"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// The gateway's VM firewall (04 §5.5).

// IPFilterSet is the ipset PVE's ipfilter option reads for net0.
const IPFilterSet = vmfw.IPFilterSet

// Rule comments (04 §5.4), after the host's naming family's prefix (08
// rule 3.5). Comments are not part of the digest: rules written under the
// other family are not rewritten for them.
const (
	CommentProxyTCP = "proxy-tcp"
	CommentProxyUDP = "proxy-udp"
	CommentRelay    = "relay"
	CommentICMP     = "icmp"
	CommentService  = "svc"
)

// VMRule is one VM firewall rule as compared and digested.
type VMRule = vmfw.Rule

// GatewayFirewall is the desired VM firewall of a gateway.
type GatewayFirewall = vmfw.Firewall

// gatewayOptions are the VM firewall options (option names and defaults
// verified, 04 §5.5).
var gatewayOptions = map[string]string{
	"enable": "1", "policy_in": "DROP", "policy_out": "DROP", "macfilter": "1", "ipfilter": "1",
	"dhcp": "0", "ndp": "0", "radv": "0",
}

// GatewayCaps is what a gateway can do beyond recipe 2, by the recipe of the
// template it was cloned from.
type GatewayCaps struct {
	// ICMP: the work VM pings out (recipe 3, 08 rule 5.19).
	ICMP bool
	// Services: open service ports are forwarded (recipe 4, 08 rule 5.20).
	Services bool
}

// DesiredGatewayFirewall computes the firewall of a tenant spec on host
// number host of naming family n. caps.ICMP adds rule 4, the work VM's ping,
// and caps.Services rule 5 when service ports are open (04 §5.5). Rule 5's
// source is the host's own egress network address, from the host number and
// never from the declaration (invariant 15).
func DesiredGatewayFirewall(s *resources.TenantSpec, n core.Names, host int, caps GatewayCaps) GatewayFirewall {
	g := s.Gateway
	opts := map[string]string{}
	for k, v := range gatewayOptions {
		opts[k] = v
	}
	fw := GatewayFirewall{
		Options: opts,
		IPSet:   []string{hostIP(g.EgressAddress)},
		Rules: []VMRule{
			{Type: "out", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Dest: g.Proxy.Address, DPort: strconv.Itoa(g.Proxy.Port), Enable: true, Comment: n.Mark(CommentProxyTCP)},
			{Type: "out", Action: "ACCEPT", Iface: "net0", Proto: "udp", Dest: g.Proxy.Address, Enable: true, Comment: n.Mark(CommentProxyUDP)},
			{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: g.Relay.AllowFrom, DPort: strconv.Itoa(g.Relay.Port), Enable: true, Comment: n.Mark(CommentRelay)},
		},
	}
	if caps.ICMP {
		fw.Rules = append(fw.Rules, VMRule{Type: "out", Action: "ACCEPT", Iface: "net0", Proto: "icmp", ICMPType: "echo-request", Enable: true, Comment: n.Mark(CommentICMP)})
	}
	if ports := g.ServicePorts(); caps.Services && len(ports) > 0 {
		list := make([]string, len(ports))
		for i, p := range ports {
			list[i] = strconv.Itoa(p)
		}
		fw.Rules = append(fw.Rules, VMRule{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: core.GwoutGateway(host),
			DPort: strings.Join(list, ","), Enable: true, Comment: n.Mark(CommentService)})
	}
	return fw
}

// inv15Firewall is invariant 15 on a firewall about to be written.
func inv15Firewall(id invariants.Identity, s *resources.TenantSpec, f GatewayFirewall) error {
	rules := make([]invariants.GatewayFirewallRule, 0, len(f.Rules))
	for _, r := range f.Rules {
		rules = append(rules, invariants.GatewayFirewallRule{Type: r.Type, Action: r.Action, Iface: r.Iface, Proto: r.Proto, Source: r.Source, DPort: r.DPort, Enable: r.Enable})
	}
	return invariants.Inv15GatewayFirewall(id, s, f.Options["policy_in"], rules)
}

// observedFirewall reads the gateway's VM firewall in the same shape.
func (c *Controller) observedFirewall(ctx context.Context, vmid int) (GatewayFirewall, error) {
	return vmfw.Observe(ctx, c.A.PVE, vmid, gatewayOptions)
}

// errGatewayGone: the gateway VM of this incarnation is not on its VMID.
var errGatewayGone = errors.New("the gateway VM is not there")

// gatewayThere makes sure the gateway VM of this incarnation is on its
// VMID before its firewall is compared or written: the VM firewall API
// does not check, and a write after the VM is gone recreates its file (04
// §4.7, 07 §2.13).
func (c *Controller) gatewayThere(ctx context.Context, t *tn) error {
	cfg, ok, err := c.A.PVE.VMConfig(ctx, t.spec.Gateway.VMID)
	if err != nil {
		return err
	}
	if m, mine := parseOwner(cfg); !ok || !mine || m.Tenant != t.name || m.Role != core.MarkerRoleGateway ||
		m.Incarnation != t.spec.Gateway.Incarnation {
		return reconcile.Wrap(reconcile.ClassTransient, "ApplyFailed", errGatewayGone)
	}
	return nil
}

func (c *Controller) checkFirewall(ctx context.Context, t *tn) (bool, error) {
	if err := c.gatewayThere(ctx, t); err != nil {
		return false, err
	}
	have, err := c.observedFirewall(ctx, t.spec.Gateway.VMID)
	if err != nil {
		return false, err
	}
	return have.Digest() == DesiredGatewayFirewall(&t.spec, t.names, t.host, c.gwCaps(ctx, t)).Digest(), nil
}

// applyFirewall writes the VM firewall. Rule changes add the new rules on
// top first and delete the old ones after: with the default policy DROP
// nothing is open in between (04 §4.5).
func (c *Controller) applyFirewall(ctx context.Context, t *tn) error {
	return c.writeFirewall(ctx, t, opGwFW)
}

// writeFirewall is applyFirewall with the operation name of the caller
// (the step or the health correction).
func (c *Controller) writeFirewall(ctx context.Context, t *tn, op string) error {
	w := vmfw.Writer{Engine: c.A.Engine, PVE: c.A.PVE, Op: op, Owner: t.owner, VMID: t.spec.Gateway.VMID,
		There: func(ctx context.Context) error { return c.gatewayThere(ctx, t) },
		Check: func(want GatewayFirewall) error { return inv15Firewall(c.A.Identity(), &t.spec, want) }}
	return w.Write(ctx, DesiredGatewayFirewall(&t.spec, t.names, t.host, c.gwCaps(ctx, t)))
}

// fwFile is the VM firewall file (04 §4.6 step 6).
func (c *Controller) fwFile(vmid int) string {
	return filepath.Join(c.A.Paths().Root, "/etc/pve/firewall", strconv.Itoa(vmid)+".fw")
}

// TODO(owner): whether PVE removes /etc/pve/firewall/<vmid>.fw when a VM is
// destroyed is still to be verified (04 §4.6 step 6, 04 §13); the agent
// removes a leftover file itself.
//
// removeFWFile deletes a VM's firewall file left after the VM is gone.
func (c *Controller) removeFWFile(ctx context.Context, t *tn, vmid int) error {
	a := c.A
	if _, ok, err := a.PVE.VMConfig(ctx, vmid); err != nil || ok {
		return err // never the file of a VM that is still there
	}
	path := c.fwFile(vmid)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: opDelFWFile, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return "", err
			}
			return "", nil
		}})
}
