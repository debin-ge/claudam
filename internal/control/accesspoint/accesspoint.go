// Package accesspoint is the control plane's side of a host's platform
// access point (02 §10, 03 §3.2a, §4.8): setting it up and changing its
// exposure, rebuilding and deleting it, its views, and the external check
// of every account's public port.
package accesspoint

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// DefaultSizes are the access point's sizes when the first PATCH gives
// none (03 §4.8; 2048 MiB per the owner, 04 §14.1).
var DefaultSizes = resources.Sizes{Cores: 2, MemoryMiB: 2048, DiskGiB: 4}

// Host phases before enrollment finished (enroll package names).
var notEnrolled = []string{"Registered", "Enrolling", "EnrollFailed"}

// Service changes access points. Kick wakes a host's delivery loop.
type Service struct {
	DB    *pg.DB
	Vault *vault.Vault
	Kick  func(host string)
}

func (s *Service) kick(host string) {
	if s.Kick != nil {
		s.Kick(host)
	}
}

// Settings is what PATCH merges into (03 §4.8).
type Settings struct {
	Template string                 `json:"template"`
	Sizes    resources.Sizes        `json:"sizes"`
	Exposure resources.ExposureSpec `json:"exposure"`
}

// Result is the answer of PATCH, rebuild and delete. Spec is the view of
// SpecView: accounts without key material.
type Result struct {
	Name       string         `json:"name"`
	Generation int64          `json:"generation"`
	Spec       map[string]any `json:"spec,omitempty"`
	Endpoint   *Endpoint      `json:"endpoint,omitempty"`
}

// Endpoint is the host's public address and external port range.
type Endpoint struct {
	Address string `json:"address"`
	Ports   string `json:"ports"`
}

func invalid(field, format string, args ...any) error {
	return resources.Errf(resources.CodeSchemaInvalidValue, format, args...).WithDetail("field", field)
}

func conflict(format string, args ...any) error {
	return resources.Errf(resources.CodeConflict, format, args...)
}

// MergeFunc applies a JSON merge patch (RFC 7396) to doc.
type MergeFunc func(doc, patch []byte) ([]byte, error)

// Patch applies a merge patch to the host's access point settings (03
// §4.8). The first one creates ap-<n> with every other field filled in;
// later ones change basePort, template and sizes.
func (s *Service) Patch(ctx context.Context, host string, patch []byte, merge MergeFunc) (Result, error) {
	var res Result
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		h, hc, err := s.hostReady(ctx, tx, host)
		if err != nil {
			return err
		}
		if err := tenants.LockAccessPoints(ctx, tx, host); err != nil {
			return err
		}
		ap, err := tenants.LiveAccessPoint(ctx, tx, host)
		first := errors.Is(err, pg.ErrNotFound)
		if err != nil && !first {
			return err
		}
		base := Settings{Sizes: DefaultSizes, Exposure: resources.ExposureSpec{BasePort: core.AccessBasePortDefault}}
		if !first {
			if ap.Spec.State != resources.StatePresent {
				return conflict("access point %s on %s is being deleted", ap.Name, host)
			}
			base = Settings{Template: ap.Spec.Template, Sizes: ap.Spec.Sizes, Exposure: ap.Spec.Exposure}
		}
		baseJSON, err := json.Marshal(base)
		if err != nil {
			return err
		}
		merged, err := merge(baseJSON, patch)
		if err != nil {
			return invalid("", "not a JSON merge patch: %v", err)
		}
		var set Settings
		if err := resources.DecodeStrict(merged, &set); err != nil {
			return err
		}
		if set.Template == "" {
			return resources.Errf(resources.CodeSchemaMissingField, "template is required to set up the access point").WithDetail("field", "template")
		}
		if err := checkSettings(ctx, tx, host, hc, set); err != nil {
			return err
		}
		var spec resources.AccessPointSpec
		name := ap.Name
		if first {
			var seq int
			if err := tx.QueryRow(ctx, `UPDATE hosts SET ap_next_seq = ap_next_seq + 1 WHERE name = $1 RETURNING ap_next_seq - 1`, host).Scan(&seq); err != nil {
				return err
			}
			name = core.AccessPointName(seq)
			accts, err := tenants.Accounts(ctx, tx, s.Vault, host)
			if err != nil {
				return err
			}
			spec = resources.AccessPointSpec{State: resources.StatePresent, VMID: core.PlatformVMID(h.HostNumber), Incarnation: 1,
				Storage: "local", Address: core.AccessPointAddress(h.HostNumber), Accounts: accts}
		} else {
			spec = ap.Spec
		}
		spec.Template, spec.Sizes, spec.Exposure = set.Template, set.Sizes, set.Exposure
		gen, _, err := tenants.PutAccessPoint(ctx, tx, host, name, spec)
		if err != nil {
			return err
		}
		view, err := SpecView(spec)
		if err != nil {
			return err
		}
		res = Result{Name: name, Generation: gen, Spec: view,
			Endpoint: &Endpoint{Address: h.Address, Ports: core.AccessPortSpan(spec.Exposure.BasePort)}}
		return nil
	})
	if err == nil {
		s.kick(host)
	}
	return res, err
}

// hostReady checks that host is enrolled and has a HostConfig, and
// returns both.
func (s *Service) hostReady(ctx context.Context, tx pgx.Tx, host string) (pg.Host, resources.HostConfigSpec, error) {
	var hc resources.HostConfigSpec
	h, err := s.DB.GetHost(ctx, host)
	if err != nil {
		return h, hc, err
	}
	if slices.Contains(notEnrolled, h.Phase) {
		return h, hc, conflict("host %s is %s; enroll it first", host, h.Phase)
	}
	var b []byte
	err = tx.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'HostConfig' AND name = $1 AND deleted_at IS NULL`, host).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, hc, conflict("host %s has no configuration yet", host)
	}
	if err != nil {
		return h, hc, err
	}
	return h, hc, json.Unmarshal(b, &hc)
}

// checkSettings applies the control plane's rules on top of the agent's
// (03 §4.8, 02 §10.1).
func checkSettings(ctx context.Context, tx pgx.Tx, host string, hc resources.HostConfigSpec, set Settings) error {
	if err := core.CheckAccessBasePort(set.Exposure.BasePort); err != nil {
		return invalid("exposure.basePort", "%v", err)
	}
	lo, hi := core.AccessPortRange(set.Exposure.BasePort)
	for _, r := range hc.Firewall.ExtraRules {
		if r.Dport >= lo && r.Dport <= hi {
			return invalid("exposure.basePort", "port range %d:%d contains port %d that the host's extra firewall rule %q allows", lo, hi, r.Dport, r.Comment)
		}
	}
	disk, err := accessTemplateDisk(ctx, tx, host, set.Template)
	if err != nil {
		return err
	}
	pr := hc.Capacity.PlatformReserve
	switch {
	case set.Sizes.Cores < 1 || set.Sizes.Cores > pr.Cores:
		return invalid("sizes.cores", "must be 1 to %d (capacity.platformReserve)", pr.Cores)
	case set.Sizes.MemoryMiB < 128 || set.Sizes.MemoryMiB > pr.MemoryMiB:
		return invalid("sizes.memoryMiB", "must be 128 to %d (capacity.platformReserve)", pr.MemoryMiB)
	case set.Sizes.DiskGiB > pr.DiskGiB:
		return invalid("sizes.diskGiB", "must be at most %d (capacity.platformReserve)", pr.DiskGiB)
	case set.Sizes.DiskGiB != disk:
		return invalid("sizes.diskGiB", "must be %d, the disk of template %s", disk, set.Template)
	}
	return nil
}

// accessTemplateDisk checks that name is a Present Access template of host
// and returns its disk size.
func accessTemplateDisk(ctx context.Context, tx pgx.Tx, host, name string) (int64, error) {
	var b []byte
	err := tx.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'Template' AND name = $2 AND deleted_at IS NULL`, host, name).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, invalid("template", "no template %s on %s", name, host)
	}
	if err != nil {
		return 0, err
	}
	var t resources.TemplateSpec
	if err := json.Unmarshal(b, &t); err != nil {
		return 0, err
	}
	if t.Role != resources.RoleAccess || t.State != resources.StatePresent {
		return 0, invalid("template", "template %s is not a present Access template", name)
	}
	return t.Sizes.DiskGiB, nil
}

// live reads the host's access point for a change: it must exist and be
// Present.
func live(ctx context.Context, tx pgx.Tx, host string) (tenants.AccessPoint, error) {
	if err := tenants.LockAccessPoints(ctx, tx, host); err != nil {
		return tenants.AccessPoint{}, err
	}
	ap, err := tenants.LiveAccessPoint(ctx, tx, host)
	if errors.Is(err, pg.ErrNotFound) {
		return ap, resources.Errf(resources.CodeNotFound, "host %s has no access point", host)
	}
	return ap, err
}

// Rebuild raises the incarnation (03 §4.8), optionally with another
// template.
func (s *Service) Rebuild(ctx context.Context, host, template string) (Result, error) {
	var res Result
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		ap, err := live(ctx, tx, host)
		if err != nil {
			return err
		}
		if ap.Spec.State != resources.StatePresent {
			return conflict("access point %s on %s is being deleted", ap.Name, host)
		}
		if template != "" {
			disk, err := accessTemplateDisk(ctx, tx, host, template)
			if err != nil {
				return err
			}
			if disk != ap.Spec.Sizes.DiskGiB {
				return invalid("template", "template %s has a %d GiB disk, the access point's sizes.diskGiB is %d", template, disk, ap.Spec.Sizes.DiskGiB)
			}
			ap.Spec.Template = template
		}
		ap.Spec.Incarnation++
		gen, _, err := tenants.PutAccessPoint(ctx, tx, host, ap.Name, ap.Spec)
		res = Result{Name: ap.Name, Generation: gen}
		return err
	})
	if err == nil {
		s.kick(host)
	}
	return res, err
}

// Delete declares the access point Absent (03 §4.8); deleting it again is
// not an error.
func (s *Service) Delete(ctx context.Context, host string) (Result, error) {
	var res Result
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		ap, err := live(ctx, tx, host)
		if err != nil {
			return err
		}
		ap.Spec.State = resources.StateAbsent
		gen, _, err := tenants.PutAccessPoint(ctx, tx, host, ap.Name, ap.Spec)
		res = Result{Name: ap.Name, Generation: gen}
		return err
	})
	if err == nil {
		s.kick(host)
	}
	return res, err
}

// ---------- views ----------

// AccountsView replaces spec.accounts in views: no key material (03 §4.8).
type AccountsView struct {
	Count   int      `json:"count"`
	Tenants []string `json:"tenants"`
}

// SpecView is an access point spec as the API shows it: spec.accounts
// replaced by their count and tenant ids, no keys (03 §4.8).
func SpecView(spec resources.AccessPointSpec) (map[string]any, error) {
	b, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(spec.Accounts))
	for _, a := range spec.Accounts {
		ids = append(ids, a.Tenant)
	}
	out["accounts"] = AccountsView{Count: len(ids), Tenants: ids}
	return out, nil
}

// CheckedAccount is one account of the external check view.
type CheckedAccount struct {
	Tenant string `json:"tenant"`
	Port   *int   `json:"port"`
	Result string `json:"result"`
}

// View is GET /api/v1/hosts/{h}/access-point.
type View struct {
	Name          string          `json:"name"`
	Generation    int64           `json:"generation"`
	Spec          map[string]any  `json:"spec"`
	Status        json.RawMessage `json:"status"`
	Endpoint      Endpoint        `json:"endpoint"`
	ExternalCheck *CheckView      `json:"externalCheck"`
}

// CheckView is the external check part of View.
type CheckView struct {
	At       string           `json:"at"`
	Accounts []CheckedAccount `json:"accounts"`
}

// GetView builds the access point view; pg.ErrNotFound if the host has
// none.
func GetView(ctx context.Context, db *pg.DB, host string) (View, error) {
	var v View
	h, err := db.GetHost(ctx, host)
	if err != nil {
		return v, err
	}
	ap, err := tenants.LiveAccessPoint(ctx, db.Pool, host)
	if err != nil {
		return v, err
	}
	spec, err := SpecView(ap.Spec)
	if err != nil {
		return v, err
	}
	v = View{Name: ap.Name, Generation: ap.Generation, Spec: spec, Status: json.RawMessage("null"),
		Endpoint: Endpoint{Address: h.Address, Ports: core.AccessPortSpan(ap.Spec.Exposure.BasePort)}}
	if st, err := db.GetStatus(ctx, host, resources.KindAccessPoint, ap.Name); err == nil && len(st.Status) > 0 {
		v.Status = st.Status
	}
	c, err := tenants.GetExternalCheck(ctx, db.Pool, host)
	if err != nil || c == nil {
		return v, err
	}
	slots, err := slotsOf(ctx, db, host)
	if err != nil {
		return v, err
	}
	cv := &CheckView{At: c.At.UTC().Format(timeLayout), Accounts: []CheckedAccount{}}
	for _, id := range sortedKeys(c.Accounts) {
		ca := CheckedAccount{Tenant: id, Result: c.Accounts[id]}
		if sl, ok := slots[id]; ok {
			p := core.AccessPort(ap.Spec.Exposure.BasePort, sl)
			ca.Port = &p
		}
		cv.Accounts = append(cv.Accounts, ca)
	}
	v.ExternalCheck = cv
	return v, nil
}

const timeLayout = "2006-01-02T15:04:05Z07:00"

func slotsOf(ctx context.Context, db *pg.DB, host string) (map[string]int, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, slot FROM tenants WHERE host = $1 AND slot IS NOT NULL AND purged_at IS NULL`, host)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for rows.Next() {
		var id string
		var sl int
		if err := rows.Scan(&id, &sl); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = sl
	}
	rows.Close()
	return out, rows.Err()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Summary is the accessPoint of a host in GET /api/v1/status (03 §4.2).
type Summary struct {
	Phase         string         `json:"phase"`
	ExternalCheck *CheckSummary  `json:"externalCheck"`
	Accounts      map[string]int `json:"accounts"`
}

// CheckSummary sums up the latest external check.
type CheckSummary struct {
	Result string   `json:"result"`
	Failed []string `json:"failed"`
}

// Summary results (03 §4.2).
const (
	SummaryPass         = "Pass"
	SummaryFailed       = "Failed"
	SummaryInconclusive = "Inconclusive"
)

// GetSummary builds a host's access point summary; nil if it has none.
func GetSummary(ctx context.Context, db *pg.DB, host string) (*Summary, error) {
	ap, err := tenants.LiveAccessPoint(ctx, db.Pool, host)
	if errors.Is(err, pg.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sum := &Summary{Accounts: map[string]int{"active": 0, "pending": 0, "failed": 0, "inactive": 0}}
	if st, err := db.GetStatus(ctx, host, resources.KindAccessPoint, ap.Name); err == nil {
		sum.Phase = st.Phase
		var s resources.AccessPointStatus
		if json.Unmarshal(st.Status, &s) == nil {
			for _, a := range s.Accounts {
				switch a.State {
				case resources.AccountActive:
					sum.Accounts["active"]++
				case resources.AccountPending:
					sum.Accounts["pending"]++
				case resources.AccountFailed:
					sum.Accounts["failed"]++
				case resources.AccountInactive:
					sum.Accounts["inactive"]++
				}
			}
		}
	} else if !errors.Is(err, pg.ErrNotFound) {
		return nil, err
	}
	c, err := tenants.GetExternalCheck(ctx, db.Pool, host)
	if err != nil {
		return nil, err
	}
	if c != nil && len(c.Accounts) > 0 {
		cs := &CheckSummary{Result: SummaryPass, Failed: []string{}}
		inconclusive := false
		for _, id := range sortedKeys(c.Accounts) {
			switch c.Accounts[id] {
			case ResultUnreachable, ResultHostKeyMismatch:
				cs.Failed = append(cs.Failed, id)
			case ResultInconclusive:
				inconclusive = true
			}
		}
		switch {
		case len(cs.Failed) > 0:
			cs.Result = SummaryFailed
		case inconclusive:
			cs.Result = SummaryInconclusive
		}
		sum.ExternalCheck = cs
	}
	return sum, nil
}
