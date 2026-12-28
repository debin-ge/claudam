package tenants

import (
	"cmp"
	"context"
	"crypto/rand"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/software"
	"claudam/internal/core"
	"claudam/internal/resources"
)

// The port of the install item that asks for one (08 rule 5.25; 02 §4.3):
// the tenant's Meridian port, picked at random when it has none. It is in
// the same declaration as the script that uses it, and marked from the
// start, so it is never open without a key.

// Item ports are picked from this range: clear of the ports the gateway
// uses and of the ones Linux hands out for outgoing connections.
const (
	itemPortMin = 20000
	itemPortMax = 29999
)

// ReasonServicePortsFull: an install item needs a port and the tenant has
// as many open as it may (02 §7.4).
const ReasonServicePortsFull = "ServicePortsFull"

// NeedsPort reports whether one of the items asks for a port.
func NeedsPort(items []resources.SoftwareItem) bool {
	return slices.ContainsFunc(items, func(it resources.SoftwareItem) bool { return strings.Contains(it.Script, software.PortMark) })
}

// GivePort puts the number of t's Meridian port into the scripts of spec
// that ask for one, and opens the port first when t has none. The caller
// has checked that it can be opened.
func GivePort(ctx context.Context, tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error {
	if !NeedsPort(spec.Work.Software) {
		return nil
	}
	p, ok := meridianPort(t.Services)
	if !ok {
		n, err := pickItemPort(t.Services)
		if err != nil {
			return err
		}
		p = ServicePort{Port: n, Protocol: ProtocolHTTP, Meridian: true}
		list := append(slices.Clone(t.Services), p)
		slices.SortFunc(list, func(a, b ServicePort) int { return cmp.Compare(a.Port, b.Port) })
		if err := setServices(ctx, tx, t.ID, list); err != nil {
			return err
		}
		t.Services = list
		spec.Gateway.Services = &resources.TenantServicesSpec{Ports: portNumbers(list)}
	}
	spec.Work.Software = withPort(spec.Work.Software, p.Port)
	return nil
}

// withPort returns the items with the port in place of the mark; items
// itself is shared between tenants and stays as it is.
func withPort(items []resources.SoftwareItem, port int) []resources.SoftwareItem {
	out := slices.Clone(items)
	for i := range out {
		out[i].Script = strings.ReplaceAll(out[i].Script, software.PortMark, strconv.Itoa(port))
	}
	return out
}

func pickItemPort(open []ServicePort) (int, error) {
	for {
		n, err := rand.Int(rand.Reader, big.NewInt(itemPortMax-itemPortMin+1))
		if err != nil {
			return 0, err
		}
		if p := itemPortMin + int(n.Int64()); !slices.Contains(portNumbers(open), p) {
			return p, nil
		}
	}
}

// givePort is GivePort for a tenant that has a host already: a port it
// would have to open is refused for the same reasons as one the operator
// opens, except that the tenant need not have been delivered and may be in a
// handover: that waits for the reset which opens it (cleanup).
func (s *Service) givePort(ctx context.Context, tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error {
	if _, has := meridianPort(t.Services); !has && NeedsPort(spec.Work.Software) {
		if len(t.Services) >= core.MaxServicePorts {
			return resources.Errf(resources.CodeConflict, "tenant %s has %d ports open, the most there can be, and an install item needs one; close one first",
				t.ID, len(t.Services)).WithDetail("reason", ReasonServicePortsFull)
		}
		b, err := s.portsUnavailable(ctx, tx, t.HostName(), *spec)
		if err != nil {
			return err
		}
		if b != nil {
			return b.conflict(*t)
		}
	}
	return GivePort(ctx, tx, t, spec)
}
