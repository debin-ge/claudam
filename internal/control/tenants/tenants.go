// Package tenants is the control plane's side of a tenant (01 §5.6): the
// tenants row and its history, the full spec the control plane declares,
// the generated key material, proxy swaps, incarnations, destroy and
// undelete, and the purge after the agent finished deleting.
package tenants

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/vault"
	"claudam/internal/control/proxies"
	"claudam/internal/control/secrets"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Control-plane phases (01 §5.6).
const (
	Requested       = "Requested"
	Scheduled       = "Scheduled"
	Unschedulable   = "Unschedulable"
	Declared        = "Declared"
	Converging      = "Converging"
	Ready           = "Ready"
	ProxySwapping   = "ProxySwapping"
	Blocked         = "Blocked"
	Failed          = "Failed"
	Degraded        = "Degraded"
	Updating        = "Updating"
	PendingDeletion = "PendingDeletion"
	Deleting        = "Deleting"
	Deleted         = "Deleted"
	Purged          = "Purged"
)

// Phases lists the control-plane phases of a tenant in lifecycle order
// (01 §5.6, 03 §4.6); GET /api/v1/meta gives them to the web admin.
var Phases = []string{Requested, Scheduled, Unschedulable, Declared, Converging, Ready, ProxySwapping, Blocked, Failed,
	Degraded, Updating, PendingDeletion, Deleting, Deleted, Purged}

// Control-plane phase reasons (01 §5.6 "实现时定下的几处细节").
const (
	ReasonNoSchedulableHost    = "NoSchedulableHost"
	ReasonNoFreeProxy          = "NoFreeProxy"
	ReasonInsufficientCapacity = "InsufficientCapacity"
	// ReasonAgentTooOld: a tenant with install items found no host whose
	// agent is at schema revision 3 with its upgrade confirmed (03 §3.2).
	ReasonAgentTooOld = "AgentTooOld"
	// ReasonSoftwareInvalid: the install items together are over the limits
	// of 02 §4.3, or one lacks an item it requires in front of it (03 §3.2).
	ReasonSoftwareInvalid    = "SoftwareInvalid"
	ReasonProxySwapLimit     = "ProxySwapLimit"
	ReasonProxySwapSuspended = "ProxySwapSuspended"
	ReasonRejectedPrefix     = "Rejected:"
	ReasonWaitingForDelete   = "WaitingForDelete"
)

// Tenant is a tenants row without key material.
type Tenant struct {
	ID                string
	Host              *string
	Slot              *int
	Phase             string
	PhaseReason       string
	ProxyID           *int64
	ProxySwaps        int
	EverReady         bool
	DeliveredAt       *time.Time
	DeleteAfter       *time.Time
	PowerBeforeDelete *string
	PhaseBeforeDelete *string
	IdempotencyKey    *string
	Note              string
	PurgedAt          *time.Time
	CreatedAt         time.Time
	// Software is the install items of its declaration, by name, in install
	// order (05 §2.3); empty before it is scheduled, never nil.
	Software []string
	// Services are the work VM ports open to the outside, by port (05
	// §2.3); never nil.
	Services []ServicePort
	// Nil for work VMs that predate port protection. Zero until the first Ready.
	MeridianReadyInc *int64 `json:"-"`
	// OwnerID is the portal user the tenant belongs to (05 §2.8). While
	// Ownership is Transferring it is still the one it is taken from, and
	// NextOwnerID the one who gets it (nil: nobody).
	OwnerID      *string
	OwnerVersion int64
	Ownership    string
	NextOwnerID  *string
	// TransferIncarnation is the work VM's incarnation when the handover
	// started; 0 before there was one.
	TransferStartedAt   *time.Time
	TransferIncarnation int64
}

// HostName is the host or "".
func (t Tenant) HostName() string {
	if t.Host == nil {
		return ""
	}
	return *t.Host
}

const cols = `id, host, slot, phase, phase_reason, proxy_id, proxy_swaps, ever_ready, delivered_at, delete_after,
	power_before_delete, phase_before_delete, idempotency_key, note, purged_at, created_at, software, service_ports, meridian_ready_inc,
	owner_user_id, owner_version, ownership_state, next_owner_user_id, transfer_started_at, COALESCE(transfer_work_incarnation, 0)`

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func scan(r pgx.Row) (Tenant, error) {
	var t Tenant
	err := r.Scan(&t.ID, &t.Host, &t.Slot, &t.Phase, &t.PhaseReason, &t.ProxyID, &t.ProxySwaps, &t.EverReady, &t.DeliveredAt,
		&t.DeleteAfter, &t.PowerBeforeDelete, &t.PhaseBeforeDelete, &t.IdempotencyKey, &t.Note, &t.PurgedAt, &t.CreatedAt, &t.Software, &t.Services, &t.MeridianReadyInc,
		&t.OwnerID, &t.OwnerVersion, &t.Ownership, &t.NextOwnerID, &t.TransferStartedAt, &t.TransferIncarnation)
	if t.Software == nil {
		t.Software = []string{}
	}
	if t.Services == nil {
		t.Services = []ServicePort{}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return t, pg.ErrNotFound
	}
	return t, err
}

// Get reads a tenant.
func Get(ctx context.Context, q Querier, id string) (Tenant, error) {
	return scan(q.QueryRow(ctx, `SELECT `+cols+` FROM tenants WHERE id = $1`, id))
}

// Lock reads a tenant FOR UPDATE.
func Lock(ctx context.Context, tx pgx.Tx, id string) (Tenant, error) {
	return scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM tenants WHERE id = $1 FOR UPDATE`, id))
}

// Filter selects tenants to list.
type Filter struct {
	Phase, Host, After, IdempotencyKey string
	// Owner is a portal user; one being taken from counts.
	Owner         string
	Limit         int
	IncludePurged bool
}

// List lists tenants by id.
func List(ctx context.Context, q Querier, f Filter) ([]Tenant, error) {
	if f.Limit <= 0 || f.Limit > 1000 {
		f.Limit = 1000
	}
	rows, err := q.Query(ctx, `SELECT `+cols+` FROM tenants WHERE ($1 = '' OR phase = $1) AND ($2 = '' OR host = $2) AND id > $3
		AND ($4 OR purged_at IS NULL) AND ($5 = '' OR idempotency_key = $5) AND ($7 = '' OR owner_user_id = $7) ORDER BY id LIMIT $6`,
		f.Phase, f.Host, f.After, f.IncludePurged, f.IdempotencyKey, f.Limit, f.Owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Tenant, error) { return scan(r) })
}

// SetPhase moves a tenant to phase to and appends history when the phase
// changes; a new reason alone is stored without history.
func SetPhase(ctx context.Context, tx pgx.Tx, t *Tenant, to, reason string, gen int64) error {
	if t.Phase == to && t.PhaseReason == reason {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET phase = $2, phase_reason = $3, updated_at = now() WHERE id = $1`, t.ID, to, reason); err != nil {
		return err
	}
	if t.Phase != to {
		var g *int64
		if gen > 0 {
			g = &gen
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_history (tenant_id, from_phase, to_phase, reason, generation) VALUES ($1, $2, $3, $4, $5)`,
			t.ID, t.Phase, to, reason, g); err != nil {
			return err
		}
	}
	t.Phase, t.PhaseReason = to, reason
	return nil
}

// HistoryEntry is one tenant_history row.
type HistoryEntry struct {
	// ID orders the entries; GET /api/v1/tenants/{id}/history pages
	// with it (03 §4.9).
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	Reason     string    `json:"reason"`
	Generation *int64    `json:"generation"`
}

// History lists a tenant's phase changes, oldest first.
func History(ctx context.Context, q Querier, id string) ([]HistoryEntry, error) {
	rows, err := q.Query(ctx, `SELECT id, at, from_phase, to_phase, reason, generation FROM tenant_history WHERE tenant_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	return collectHistory(rows)
}

// HistoryPage lists up to limit of a tenant's phase changes, newest first,
// older than entry before (0: from the newest), and how many it has in
// all (03 §4.9).
func HistoryPage(ctx context.Context, q Querier, id string, before int64, limit int) ([]HistoryEntry, int, error) {
	var total int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM tenant_history WHERE tenant_id = $1`, id).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := q.Query(ctx, `SELECT id, at, from_phase, to_phase, reason, generation FROM tenant_history
		WHERE tenant_id = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`, id, before, limit)
	if err != nil {
		return nil, 0, err
	}
	h, err := collectHistory(rows)
	return h, total, err
}

func collectHistory(rows pgx.Rows) ([]HistoryEntry, error) {
	h, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (HistoryEntry, error) {
		var h HistoryEntry
		err := r.Scan(&h.ID, &h.At, &h.From, &h.To, &h.Reason, &h.Generation)
		return h, err
	})
	if h == nil {
		h = []HistoryEntry{}
	}
	return h, err
}

// ---------- spec ----------

// Defaults the control plane fills in (01 §7.3: the agent never does).
var (
	GatewaySizes = resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2}   // 04 §5.3
	WorkSizes    = resources.Sizes{Cores: 2, MemoryMiB: 4096, DiskGiB: 40} // 08 4.1
	Limits       = resources.LimitsSpec{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100}
	DoH          = "1.1.1.1"
	DiskLimits   = resources.DiskLimitsSpec{IOPSRead: 30000, IOPSWrite: 6000, MBpsRead: 160, MBpsWrite: 160, // 04 §5.2
		BurstIOPSRead: 60000, BurstIOPSWrite: 12000, BurstMBpsRead: 320, BurstMBpsWrite: 320, BurstSeconds: 60}
)

// SpecParams are the scheduling results a new spec is built from.
type SpecParams struct {
	ID, Storage           string
	HostNumber, Slot      int
	GatewayTemplate       string
	WorkTemplate          string
	Proxy                 proxies.Proxy
	ProxySecretVersion    int64
	PasswordSecretVersion int64
	PlatformPublicKey     string
	// Software is copied into work.software; empty leaves the field out.
	Software []resources.SoftwareItem
}

// BuildSpec fills every field of a new tenant's spec (02 §4.1).
func BuildSpec(p SpecParams) resources.TenantSpec {
	return resources.TenantSpec{
		State: resources.StatePresent, Slot: p.Slot, Storage: p.Storage,
		Templates: resources.TenantTemplates{Gateway: p.GatewayTemplate, Work: p.WorkTemplate},
		Network:   resources.TenantNetwork{VNet: core.TenantVNet(p.ID)},
		Gateway: resources.GatewaySpec{
			VMID: core.GatewayVMID(p.HostNumber, p.Slot), Incarnation: 1, Sizes: GatewaySizes,
			EgressAddress: core.EgressAddress(p.HostNumber, p.Slot), InnerAddress: core.InnerGatewayAddress,
			Proxy: resources.ProxySpec{Address: p.Proxy.Address, Port: p.Proxy.Port, UDP: true,
				Credentials: resources.SecretRef{Name: core.ProxySecretName(p.ID), Version: p.ProxySecretVersion}},
			Limits: Limits,
			Relay:  resources.RelaySpec{Port: core.RelayPort, AllowFrom: core.PlatformAddress(p.HostNumber)},
			DNS:    resources.DNSSpec{DoH: DoH},
		},
		Work: resources.WorkSpec{
			VMID: core.WorkVMID(p.HostNumber, p.Slot), Incarnation: 1, Sizes: WorkSizes,
			Address: core.InnerWorkAddress, Power: resources.PowerUnmanaged,
			RootPasswordHash:  resources.SecretRef{Name: core.WorkPasswordSecretName(p.ID), Version: p.PasswordSecretVersion},
			PlatformPublicKey: p.PlatformPublicKey, DiskLimits: DiskLimits, Software: declaredSoftware(p.Software),
		},
	}
}

// declaredSoftware is the work.software of a declaration: nil (the field
// left out) for no items, so a tenant without them keeps the bytes it
// had before the field existed (02 §4.3).
func declaredSoftware(items []resources.SoftwareItem) []resources.SoftwareItem {
	if len(items) == 0 {
		return nil
	}
	return items
}

// Execer is what SetNote needs: a pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// SetNote replaces a tenant's note (03 §4.9): the control plane only, no
// generation. 409 Conflict for a purged tenant (or none: callers look it
// up first).
func SetNote(ctx context.Context, q Execer, id, note string) error {
	tag, err := q.Exec(ctx, `UPDATE tenants SET note = $2 WHERE id = $1 AND purged_at IS NULL`, id, note)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return resources.Errf(resources.CodeConflict, "tenant %s is purged", id)
	}
	return nil
}

// SetSoftware stores the names of the declaration's install items (05 §2.3).
func SetSoftware(ctx context.Context, tx pgx.Tx, t *Tenant, names []string) error {
	if names == nil {
		names = []string{}
	}
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET software = $2::jsonb, updated_at = now() WHERE id = $1`, t.ID, string(b)); err != nil {
		return err
	}
	t.Software = names
	return nil
}

// LoadSpec reads a tenant's current spec.
func LoadSpec(ctx context.Context, tx pgx.Tx, host, id string) (pg.Resource, resources.TenantSpec, error) {
	var spec resources.TenantSpec
	r, err := scanResource(tx.QueryRow(ctx, `SELECT generation, delivered_generation, spec_bytes, deleted_at FROM resources
		WHERE host = $1 AND kind = 'Tenant' AND name = $2`, host, id))
	if err != nil {
		return r, spec, err
	}
	r.Host, r.Kind, r.Name = host, resources.KindTenant, id
	err = json.Unmarshal(r.SpecBytes, &spec)
	return r, spec, err
}

func scanResource(row pgx.Row) (pg.Resource, error) {
	var r pg.Resource
	err := row.Scan(&r.Generation, &r.DeliveredGeneration, &r.SpecBytes, &r.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, pg.ErrNotFound
	}
	return r, err
}

// PutSpec validates and stores a new spec version; it returns the
// generation.
func PutSpec(ctx context.Context, tx pgx.Tx, host, id string, spec resources.TenantSpec) (int64, error) {
	if err := resources.ValidateTenant(id, &spec); err != nil {
		return 0, err
	}
	b, err := resources.Canonicalize(spec)
	if err != nil {
		return 0, err
	}
	// The agent refuses an immutable change (02 §3); refuse it here so it
	// is never declared.
	var cur []byte
	err = tx.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'Tenant' AND name = $2 AND deleted_at IS NULL`, host, id).Scan(&cur)
	switch {
	case err == nil:
		if err := resources.CheckMutability(resources.KindTenant, cur, b); err != nil {
			return 0, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, err
	}
	gen, _, err := pg.PutResource(ctx, tx, host, resources.KindTenant, id, b, nil)
	return gen, err
}

// ---------- key material ----------

// WorkPassword is a generated root password and its $6$ hash.
type WorkPassword struct {
	Plain string
	Hash  string
}

// NewWorkPassword generates a root password (01 §8.2).
func NewWorkPassword() (WorkPassword, error) {
	pw, err := core.NewPassword()
	if err != nil {
		return WorkPassword{}, err
	}
	h, err := secrets.SHA512Crypt([]byte(pw))
	if err != nil {
		return WorkPassword{}, err
	}
	return WorkPassword{Plain: pw, Hash: h}, nil
}

// PlatformKey is a tenant's platform key pair, or its access point host
// key pair (the same shape).
type PlatformKey struct {
	PublicLine string // public key line with the comment
	PrivatePEM []byte // OpenSSH private key; sealed before it is stored
}

// NewPlatformKey generates the tenant's ed25519 platform key (01 §8.2).
func NewPlatformKey(id string) (PlatformKey, error) {
	return newSSHKey("claudam:" + id)
}

// NewAccessHostKey generates the tenant's ed25519 SSH host key on the
// access point (01 §8.2, 08 rule 5.14): the sshd of this group's account
// presents it, and tenants pin it in known_hosts.
func NewAccessHostKey(id string) (PlatformKey, error) {
	return newSSHKey("claudam-ap:" + id)
}

// newSSHKey generates an ed25519 key pair. The private key is checked the
// way the agent checks an SSHPrivateKey secret (02 §6.1) before it is used,
// so a key the agent would refuse is never stored.
func newSSHKey(comment string) (PlatformKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return PlatformKey{}, err
	}
	defer clear(priv)
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return PlatformKey{}, err
	}
	blk, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return PlatformKey{}, err
	}
	pemBytes := pem.EncodeToMemory(blk)
	clear(blk.Bytes)
	if err := resources.CheckSSHPrivateKey(string(pemBytes)); err != nil {
		clear(pemBytes)
		return PlatformKey{}, fmt.Errorf("generated key fails its own check: %w", err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment
	return PlatformKey{PublicLine: line, PrivatePEM: pemBytes}, nil
}

// StoreWorkPassword seals the plaintext into the tenants row.
func StoreWorkPassword(ctx context.Context, tx pgx.Tx, v *vault.Vault, id, plain string) error {
	ct, nonce, kid, err := secrets.SealField(v, "tenants", id, "work_password", []byte(plain))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET work_password_ct = $2, work_password_nonce = $3, key_id = $4 WHERE id = $1`, id, ct, nonce, kid)
	return err
}

// StorePlatformKey seals the private key into the tenants row.
func StorePlatformKey(ctx context.Context, tx pgx.Tx, v *vault.Vault, id string, privatePEM []byte) error {
	ct, nonce, kid, err := secrets.SealField(v, "tenants", id, "platform_key", privatePEM)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET platform_key_ct = $2, platform_key_nonce = $3, key_id = $4 WHERE id = $1`, id, ct, nonce, kid)
	return err
}

// StoreAccessHostKey seals the access point host private key into the
// tenants row, with its public key next to it (05 §2.3: written together,
// cleared together).
func StoreAccessHostKey(ctx context.Context, tx pgx.Tx, v *vault.Vault, id string, privatePEM []byte) error {
	pub, err := hostPublicLine(privatePEM)
	if err != nil {
		return err
	}
	ct, nonce, kid, err := secrets.SealField(v, "tenants", id, "ap_host_key", privatePEM)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET ap_host_key_ct = $2, ap_host_key_nonce = $3, key_id = $4, ap_host_pub = $5 WHERE id = $1`,
		id, ct, nonce, kid, pub)
	return err
}

// WorkPasswordPlain opens the stored root password (credentials endpoint).
func WorkPasswordPlain(ctx context.Context, db *pg.DB, v *vault.Vault, id string) (string, error) {
	var ct, nonce []byte
	var kid *string
	if err := db.Pool.QueryRow(ctx, `SELECT work_password_ct, work_password_nonce, key_id FROM tenants WHERE id = $1`, id).Scan(&ct, &nonce, &kid); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", pg.ErrNotFound
		}
		return "", err
	}
	if ct == nil || kid == nil {
		return "", resources.Errf(resources.CodeNotFound, "tenant %s has no stored password", id)
	}
	b, err := secrets.OpenField(v, "tenants", id, "work_password", ct, nonce, *kid)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// NextSecretVersion is one past the highest stored version of name.
func NextSecretVersion(ctx context.Context, tx pgx.Tx, host, name string) (int64, error) {
	var v int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(max(version), 0) + 1 FROM secrets WHERE host = $1 AND name = $2`, host, name).Scan(&v)
	return v, err
}

// StoreProxySecret writes a new proxy-<id> version with p's credentials.
func StoreProxySecret(ctx context.Context, tx pgx.Tx, v *vault.Vault, host, id string, p proxies.Proxy) (int64, error) {
	name := core.ProxySecretName(id)
	ver, err := NextSecretVersion(ctx, tx, host, name)
	if err != nil {
		return 0, err
	}
	pw, err := proxies.Password(ctx, tx, v, p.ID)
	if err != nil {
		return 0, fmt.Errorf("opening proxy %d: %w", p.ID, err)
	}
	err = secrets.Store(ctx, tx, v, host, name, ver, resources.SecretProxyCredentials,
		map[string]string{"username": p.Username, "password": pw})
	return ver, err
}

// StorePasswordSecret writes a new workpw-<id> version with hash.
func StorePasswordSecret(ctx context.Context, tx pgx.Tx, v *vault.Vault, host, id, hash string) (int64, error) {
	name := core.WorkPasswordSecretName(id)
	ver, err := NextSecretVersion(ctx, tx, host, name)
	if err != nil {
		return 0, err
	}
	err = secrets.Store(ctx, tx, v, host, name, ver, resources.SecretPasswordHash, map[string]string{"hash": hash})
	return ver, err
}
