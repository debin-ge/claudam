package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/core"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Work VM ports open to the outside (08 rule 5.20; 02 §4.4, §7.4; 03 §4.6).
// The declaration carries the port numbers only; how the platform talks to
// a port and who may use plain HTTP is the control plane's own business.

// Why a port cannot be opened now, checked in this order (02 §7.4).
// ReasonAgentTooOld sits between NotDelivered and GatewayTemplateTooOld.
const (
	ReasonServicesDisabled      = "ServicesDisabled"
	ReasonNotDelivered          = "NotDelivered"
	ReasonGatewayTemplateTooOld = "GatewayTemplateTooOld"
	ReasonPlainHTTPUnavailable  = "PlainHttpUnavailable"
)

// Refusals about the port marked as a Meridian (02 §7.4).
const (
	ReasonMeridianPort   = "MeridianPort"
	ReasonNoMeridianPort = "NoMeridianPort"
)

// Protocols of a service port: how Caddy talks to the work VM.
const (
	ProtocolHTTP  = "http"
	ProtocolH2C   = "h2c"
	ProtocolHTTPS = "https"
)

// maxServiceNote is the longest note of a port, in characters.
const maxServiceNote = 100

// ServicePort is one item of tenants.service_ports (05 §2.3).
type ServicePort struct {
	Port      int    `json:"port"`
	Protocol  string `json:"protocol"`
	PlainHTTP bool   `json:"plainHttp"`
	Note      string `json:"note"`
	// Meridian: the platform lets a request through only with one of the
	// tenant's keys (08 rule 8.16, docs/13).
	Meridian bool `json:"meridian,omitempty"`
	// Frozen: the operator stopped this Meridian's entrance.
	Frozen bool `json:"frozen,omitempty"`
	// Held: closed since a restore or a takeover, until the operator says
	// what the port is (pg.HoldServicePorts).
	Held bool `json:"held,omitempty"`
}

// PortSetting is one item of the list a PUT sends. What it does not say of
// Meridian and Held stays as it is.
type PortSetting struct {
	Port      int
	Protocol  string
	PlainHTTP bool
	Note      string
	Meridian  *bool
	Held      *bool
}

func meridianPort(list []ServicePort) (ServicePort, bool) {
	i := slices.IndexFunc(list, func(p ServicePort) bool { return p.Meridian })
	if i < 0 {
		return ServicePort{}, false
	}
	return list[i], true
}

func badPort(field, format string, args ...any) error {
	return resources.Errf(resources.CodeSchemaInvalidValue, field+": "+format, args...).WithDetail("field", field)
}

// CheckServicePorts checks the list of a PUT, in the order it was sent:
// details.field names the item (03 §4.6).
func CheckServicePorts(list []PortSetting) error {
	bad := badPort
	if len(list) > core.MaxServicePorts {
		return bad("ports", "at most %d ports may be open", core.MaxServicePorts)
	}
	numbers := make([]int, len(list))
	for i, p := range list {
		numbers[i] = p.Port
	}
	if i, why := core.CheckServicePorts(numbers); why != "" {
		return bad(fmt.Sprintf("ports[%d].port", i), "%s", why)
	}
	for i, p := range list {
		switch p.Protocol {
		case ProtocolHTTP, ProtocolH2C, ProtocolHTTPS:
		default:
			return bad(fmt.Sprintf("ports[%d].protocol", i), "protocol must be %s, %s or %s", ProtocolHTTP, ProtocolH2C, ProtocolHTTPS)
		}
		if !utf8.ValidString(p.Note) || utf8.RuneCountInString(p.Note) > maxServiceNote || slices.ContainsFunc([]rune(p.Note), unicode.IsControl) {
			return bad(fmt.Sprintf("ports[%d].note", i), "note must be at most %d characters without control characters", maxServiceNote)
		}
	}
	return nil
}

// settle turns the list of a PUT, in the order it was sent, into the one to
// store. A port marked as a Meridian does not become an ordinary one: that
// would open it to everybody. It can only be closed.
func settle(t Tenant, list []PortSetting) ([]ServicePort, error) {
	out := make([]ServicePort, 0, len(list))
	marked := false
	for i, p := range list {
		old, open := portIn(t.Services, p.Port)
		sp := ServicePort{Port: p.Port, Protocol: p.Protocol, PlainHTTP: p.PlainHTTP, Note: p.Note, Meridian: open && old.Meridian}
		if p.Meridian != nil {
			if sp.Meridian && !*p.Meridian {
				return nil, resources.Errf(resources.CodeConflict, "port %d of tenant %s is a Meridian; it cannot be opened as an ordinary port", p.Port, t.ID).
					WithDetail("reason", ReasonMeridianPort)
			}
			sp.Meridian = *p.Meridian
		}
		field := fmt.Sprintf("ports[%d].", i)
		if sp.Meridian {
			switch {
			case marked:
				return nil, badPort(field+"meridian", "a tenant has one Meridian port at most")
			case p.Protocol != ProtocolHTTP:
				return nil, badPort(field+"protocol", "the Meridian port must be %s", ProtocolHTTP)
			case p.PlainHTTP:
				return nil, badPort(field+"plainHttp", "the Meridian port does not take plain HTTP: the key would travel in the clear")
			}
			marked = true
			sp.Frozen = open && old.Frozen
		} else {
			sp.Held = open && old.Held
		}
		if p.Held != nil {
			if *p.Held && !sp.Held {
				return nil, badPort(field+"held", "held can only be taken away")
			}
			sp.Held = *p.Held
		}
		out = append(out, sp)
	}
	slices.SortFunc(out, func(a, b ServicePort) int { return a.Port - b.Port })
	return out, nil
}

func portNumbers(list []ServicePort) []int {
	out := make([]int, len(list))
	for i, p := range list {
		out[i] = p.Port
	}
	return out
}

func portIn(list []ServicePort, port int) (ServicePort, bool) {
	for _, p := range list {
		if p.Port == port {
			return p, true
		}
	}
	return ServicePort{}, false
}

// SetServicePorts replaces the ports a tenant has open (03 §4.6). A changed
// set of ports is a new generation of the declaration; protocol, plainHttp
// and note alone are not, they take effect with the route table. Closing the
// Meridian port deletes its keys. It returns the current generation, 0 for a
// tenant without a declaration.
func (s *Service) SetServicePorts(ctx context.Context, id string, list []PortSetting) (int64, error) {
	if err := CheckServicePorts(list); err != nil {
		return 0, err
	}
	var gen int64
	var host string
	changed, declared := false, false
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.Phase != Unschedulable { // refused below as not delivered
			if err := changeable(t); err != nil {
				return err
			}
		}
		want, err := settle(t, list)
		if err != nil {
			return err
		}
		host = t.HostName()
		var r pg.Resource
		var spec resources.TenantSpec
		if host != "" {
			if r, spec, err = LoadSpec(ctx, tx, host, id); err != nil {
				return err
			}
			gen = r.Generation
		}
		oldCount := len(spec.Work.MeridianPorts)
		if err := checkReservations(ctx, tx, t, &spec.Work, want); err != nil {
			return err
		}
		opens := false
		for _, p := range want {
			if _, open := portIn(t.Services, p.Port); !open {
				opens = true
			}
		}
		if opens {
			if t.Ownership == Transferring {
				return ownershipPending(t)
			}
			b, err := s.servicesBlocked(ctx, tx, t, spec)
			if err != nil {
				return err
			}
			if b != nil {
				return b.conflict(t)
			}
		}
		for _, p := range want {
			if old, open := portIn(t.Services, p.Port); p.PlainHTTP && !(open && old.PlainHTTP) {
				ok, err := plainHTTPAvailable(ctx, tx, host)
				if err != nil {
					return err
				}
				if !ok {
					return resources.Errf(resources.CodeConflict, "%s does not accept port 80 from the outside, so port %d cannot take plain HTTP", host, p.Port).
						WithDetail("reason", ReasonPlainHTTPUnavailable)
				}
				break
			}
		}
		if oldCount == len(spec.Work.MeridianPorts) && slices.Equal(want, t.Services) {
			return nil
		}
		changed = true
		if err := setServices(ctx, tx, id, want); err != nil {
			return err
		}
		if old, was := meridianPort(t.Services); was {
			if now, is := meridianPort(want); !is || now.Port != old.Port {
				if err := dropMeridianKeys(ctx, tx, id); err != nil {
					return err
				}
			}
		}
		if oldCount == len(spec.Work.MeridianPorts) && slices.Equal(portNumbers(want), portNumbers(t.Services)) {
			return nil
		}
		declared = true
		spec.Gateway.Services = nil
		if len(want) > 0 {
			spec.Gateway.Services = &resources.TenantServicesSpec{Ports: portNumbers(want)}
		}
		if gen, err = PutSpec(ctx, tx, host, id, spec); err != nil {
			return err
		}
		return afterChange(ctx, tx, &t, r.Generation, gen)
	})
	if err != nil {
		return 0, err
	}
	if changed {
		s.Routes.Refresh(ctx, id)
	}
	if declared {
		s.kick(host)
	}
	return gen, nil
}

// FreezeMeridian stops the entrance to a tenant's Meridian, or opens it
// again; the keys stay (03 §4.6). Nothing of it reaches the host, so it
// works whatever state that is in.
func (s *Service) FreezeMeridian(ctx context.Context, id string, frozen bool) error {
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(t.Services, func(p ServicePort) bool { return p.Meridian })
		if i < 0 {
			return resources.Errf(resources.CodeConflict, "tenant %s has no Meridian port", id).WithDetail("reason", ReasonNoMeridianPort)
		}
		if t.Services[i].Frozen == frozen {
			return nil
		}
		t.Services[i].Frozen = frozen
		return setServices(ctx, tx, id, t.Services)
	})
	if err != nil {
		return err
	}
	s.Routes.Refresh(ctx, id)
	return nil
}

// setServices stores the list; list is sorted by port.
func setServices(ctx context.Context, tx pgx.Tx, id string, list []ServicePort) error {
	if list == nil {
		list = []ServicePort{}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET service_ports = $2::jsonb, updated_at = now() WHERE id = $1`, id, string(b))
	return err
}

// ServicesBlocked is why no new port can be opened now.
type ServicesBlocked struct {
	Reason string `json:"reason"`
	// Template is the gateway template that is too old.
	Template string `json:"template,omitempty"`

	message string
}

func (b *ServicesBlocked) conflict(t Tenant) error {
	e := resources.Errf(resources.CodeConflict, "tenant %s cannot open a port: %s", t.ID, b.message).WithDetail("reason", b.Reason)
	if b.Template != "" {
		e = e.WithDetail("template", b.Template)
	}
	return e
}

// servicesBlocked applies the first four rows of the table in 02 §7.4; the
// fifth is about a single port. spec is unused before the tenant was
// delivered.
func (s *Service) servicesBlocked(ctx context.Context, q Querier, t Tenant, spec resources.TenantSpec) (*ServicesBlocked, error) {
	if s.ServiceDomain == "" {
		return &ServicesBlocked{Reason: ReasonServicesDisabled, message: "CLAUDAM_SERVICE_DOMAIN is not set"}, nil
	}
	if t.DeliveredAt == nil || t.Host == nil {
		return &ServicesBlocked{Reason: ReasonNotDelivered, message: "it was not delivered yet"}, nil
	}
	return s.portsUnavailable(ctx, q, *t.Host, spec)
}

// portsUnavailable is why a tenant with this spec on host can have no port,
// delivered or not.
func (s *Service) portsUnavailable(ctx context.Context, q Querier, host string, spec resources.TenantSpec) (*ServicesBlocked, error) {
	if s.ServiceDomain == "" {
		return &ServicesBlocked{Reason: ReasonServicesDisabled, message: "CLAUDAM_SERVICE_DOMAIN is not set"}, nil
	}
	ready, err := servicesAgentReady(ctx, q, host)
	if err != nil {
		return nil, err
	}
	if !ready {
		return &ServicesBlocked{Reason: ReasonAgentTooOld,
			message: fmt.Sprintf("the agent on %s needs schema revision %d with its upgrade confirmed", host, resources.RevisionServicePorts)}, nil
	}
	tpl := spec.Templates.Gateway
	ok, err := TemplateServesPorts(ctx, q, host, tpl)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &ServicesBlocked{Reason: ReasonGatewayTemplateTooOld, Template: tpl,
			message: fmt.Sprintf("its gateway is a clone of %s, built before recipe %d; rebuild the gateway from a newer template", tpl, gwapi.ServicesRecipeVersion)}, nil
	}
	return nil, nil
}

// servicesAgentReady: the agent knows gateway.services and cannot be rolled
// back to a version that does not, the same rule as for install items
// (03 §3.2).
func servicesAgentReady(ctx context.Context, q Querier, host string) (bool, error) {
	var rev int
	var status []byte
	err := q.QueryRow(ctx, `SELECT a.schema_revision, COALESCE(rs.status, 'null'::jsonb) FROM agents a
		LEFT JOIN resource_status rs ON rs.host = a.host AND rs.kind = 'HostConfig' AND rs.name = a.host WHERE a.host = $1`, host).Scan(&rev, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var hs resources.HostConfigStatus
	_ = json.Unmarshal(status, &hs)
	return rev >= resources.RevisionServicePorts && hs.Agent.UpgradeConfirmed(), nil
}

// TemplateServesPorts reports whether gateways cloned from the template can
// open ports. A template that is not there is taken for one that cannot.
func TemplateServesPorts(ctx context.Context, q Querier, host, name string) (bool, error) {
	var b []byte
	err := q.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'Template' AND name = $2 AND deleted_at IS NULL`, host, name).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var ts resources.TemplateSpec
	if err := json.Unmarshal(b, &ts); err != nil {
		return false, err
	}
	return gwapi.ServicePorts(ts.Recipe.Version), nil
}

// plainHTTPAvailable reports whether port 80 of host is open to the
// outside: an extra firewall rule says so and the rules in force are the
// declared ones (03 §4.6).
func plainHTTPAvailable(ctx context.Context, q Querier, host string) (bool, error) {
	var gen int64
	var specB, statusB []byte
	err := q.QueryRow(ctx, `SELECT r.generation, r.spec_bytes, COALESCE(rs.status, 'null'::jsonb) FROM resources r
		LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
		WHERE r.host = $1 AND r.kind = 'HostConfig' AND r.name = $1 AND r.deleted_at IS NULL`, host).Scan(&gen, &specB, &statusB)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(specB, &spec); err != nil {
		return false, err
	}
	if !slices.ContainsFunc(spec.Firewall.ExtraRules, func(r resources.FirewallRule) bool {
		return r.Iface == spec.Identity.WANBridge && r.Proto == "tcp" && r.Dport == 80 && r.Source == "" && r.Sport == 0
	}) {
		return false, nil
	}
	var hs resources.HostConfigStatus
	_ = json.Unmarshal(statusB, &hs)
	return trueAt(&hs.CommonStatus, gen, resources.CondFirewallConfirmed) && !hs.Firewall.PendingChange, nil
}

// trueAt reports whether the agent adopted gen and every condition is True
// at gen.
func trueAt(st *resources.CommonStatus, gen int64, types ...string) bool {
	for _, typ := range types {
		c, ok := st.Cond(typ)
		if !ok || c.Status != resources.CondTrue || c.ObservedGeneration != gen {
			return false
		}
	}
	return gen > 0 && st.ObservedGeneration == gen
}

// ServicesView is a tenant's services object (03 §4.6).
type ServicesView struct {
	Ports              []ServicePortView `json:"ports"`
	Blocked            *ServicesBlocked  `json:"blocked"`
	PlainHTTPAvailable bool              `json:"plainHttpAvailable"`
	// MeridianKeys is nil without a port marked as a Meridian.
	MeridianKeys *MeridianKeyCount `json:"meridianKeys"`
}

// ServicePortView is one open port.
type ServicePortView struct {
	ServicePort
	// URL is empty while CLAUDAM_SERVICE_DOMAIN is not set.
	URL string `json:"url"`
	// Live: the gateway has the port open. Whether anything listens in the
	// work VM is not looked at.
	Live bool `json:"live"`
}

// ServicesView builds the services object of t.
func (s *Service) ServicesView(ctx context.Context, q Querier, t Tenant) (ServicesView, error) {
	v := ServicesView{Ports: []ServicePortView{}}
	var spec resources.TenantSpec
	live := false
	if t.Host != nil {
		var gen int64
		var specB, statusB []byte
		err := q.QueryRow(ctx, `SELECT r.generation, r.spec_bytes, COALESCE(rs.status, 'null'::jsonb) FROM resources r
			LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
			WHERE r.host = $1 AND r.kind = 'Tenant' AND r.name = $2`, *t.Host, t.ID).Scan(&gen, &specB, &statusB)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return v, err
		default:
			if err := json.Unmarshal(specB, &spec); err != nil {
				return v, err
			}
			var ts resources.TenantStatus
			_ = json.Unmarshal(statusB, &ts)
			live = trueAt(&ts.CommonStatus, gen, resources.CondGatewayFirewalled, resources.CondGatewayConfigured)
		}
		if v.PlainHTTPAvailable, err = plainHTTPAvailable(ctx, q, *t.Host); err != nil {
			return v, err
		}
	}
	for _, p := range t.Services {
		pv := ServicePortView{ServicePort: p, Live: live}
		if s.ServiceDomain != "" {
			pv.URL = "https://" + core.ServiceHost(t.ID, p.Port, s.ServiceDomain)
		}
		v.Ports = append(v.Ports, pv)
	}
	if _, ok := meridianPort(t.Services); ok {
		n, err := countMeridianKeys(ctx, q, t.ID)
		if err != nil {
			return v, err
		}
		v.MeridianKeys = &n
	}
	if t.Phase != Unschedulable && changeable(t) != nil {
		return v, nil // going or gone: the phase says so
	}
	var err error
	v.Blocked, err = s.servicesBlocked(ctx, q, t, spec)
	return v, err
}

// mergeServices is the list after a takeover (03 §3.7): the ports of the
// declaration the agent holds, with the settings the database still has. One
// it does not know may be a Meridian, so it stays closed for now (docs/13
// §5).
func mergeServices(have []ServicePort, ports []int) []ServicePort {
	out := make([]ServicePort, 0, len(ports))
	for _, n := range ports {
		p, ok := portIn(have, n)
		if !ok {
			p = ServicePort{Port: n, Protocol: ProtocolHTTP, Held: true}
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b ServicePort) int { return a.Port - b.Port })
	return out
}

// EnableMeridianProtection enrolls a new work VM at initial scheduling or
// explicit replacement. Never infer enrollment from a port edit or Ready report.
func EnableMeridianProtection(ctx context.Context, tx pgx.Tx, t *Tenant) error {
	if t.MeridianReadyInc != nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET meridian_ready_inc=0 WHERE id=$1`, t.ID); err != nil {
		return err
	}
	t.MeridianReadyInc = new(int64)
	return nil
}

// A mark outlives the route. Only confirmation of a new work VM releases
// the previous incarnation's reservations.
func reserveMeridian(ctx context.Context, tx pgx.Tx, id string, port int, inc int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO meridian_ports (tenant_id,port,incarnation) VALUES ($1,$2,$3)
 ON CONFLICT (tenant_id,port) DO UPDATE SET incarnation=GREATEST(meridian_ports.incarnation,EXCLUDED.incarnation)`, id, port, inc)
	return err
}

func checkReservations(ctx context.Context, tx pgx.Tx, t Tenant, w *resources.WorkSpec, want []ServicePort) error {
	if t.MeridianReadyInc == nil && w.Meridian == nil && len(w.MeridianPorts) == 0 {
		return nil
	}
	var reserved []int
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT port FROM meridian_ports WHERE tenant_id=$1)`, t.ID).Scan(&reserved); err != nil {
		return err
	}
	for _, p := range want {
		if p.Meridian {
			if w.Meridian != nil && w.Meridian.Port != p.Port {
				return resources.Errf(resources.CodeConflict, "the installed Meridian uses port %d", w.Meridian.Port).WithDetail("reason", ReasonMeridianPort)
			}
			if !slices.Contains(w.MeridianPorts, p.Port) {
				var rev int
				if err := tx.QueryRow(ctx, `SELECT schema_revision FROM agents WHERE host=$1`, t.HostName()).Scan(&rev); err != nil {
					return err
				}
				if rev < resources.RevisionMeridian {
					return resources.Errf(resources.CodeConflict, "Meridian protection requires agent revision 8").WithDetail("reason", ReasonAgentTooOld)
				}
				trackPort(w, p.Port)
			}
			if err := reserveMeridian(ctx, tx, t.ID, p.Port, w.Incarnation); err != nil {
				return err
			}
		} else if !p.Held && (slices.Contains(reserved, p.Port) || slices.Contains(w.MeridianPorts, p.Port) || w.Meridian != nil && w.Meridian.Port == p.Port) {
			return resources.Errf(resources.CodeConflict, "port %d is reserved for Meridian until the work VM is replaced", p.Port).WithDetail("reason", ReasonMeridianPort)
		}
	}
	return nil
}
