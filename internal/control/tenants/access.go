package tenants

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The control plane's side of the platform access point (03 §3.2a, §4.6):
// the tenant's registered public key, the stored work VM host key, the
// account list of the host's access point and the tenant's access view.

// Control-plane reasons of an Inactive account (03 §4.6), in the order
// they are checked.
const (
	AccessPendingDeletion   = "PendingDeletion"
	AccessDeleting          = "Deleting"
	AccessNotDelivered      = "NotDelivered"
	AccessWaitingForHostKey = "WaitingForHostKey"
	AccessNoPlatformKey     = "NoPlatformKey"
	AccessAgentTooOld       = "AgentTooOld"
)

// Access states the control plane adds to the agent's four (03 §4.6).
const (
	AccessNoKey         = "NoKey"
	AccessNoAccessPoint = "NoAccessPoint"
)

// MaxKeyComment bounds the comment of a registered public key, in
// characters (03 §4.6).
const MaxKeyComment = 100

// AccessKey is a parsed public key line as registered: the two-field form
// delivered to the agent and the comment kept here.
type AccessKey struct {
	Line    string // "<type> <base64>"
	Type    string
	Comment string
}

// Fingerprint is the OpenSSH SHA256 fingerprint of the key.
func (k AccessKey) Fingerprint() string { return KeyFingerprint(k.Line) }

// KeyFingerprint is the OpenSSH SHA256 fingerprint of a "<type> <base64>"
// line, or "" if the line is not one.
func KeyFingerprint(line string) string {
	_, b64, ok := strings.Cut(line, " ")
	if !ok {
		return ""
	}
	blob, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return ""
	}
	d := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(d[:])
}

var keyLineRe = regexp.MustCompile(`^(\S+)[ \t]+(\S+)(?:[ \t]+(.*))?$`)

// rsaTypes are refused with a hint (02 §10.1: 240 accounts must fit in one
// declaration).
var rsaTypes = []string{"ssh-rsa", "rsa-sha2-256", "rsa-sha2-512", "ssh-rsa-cert-v01@openssh.com"}

func keyInvalid(format string, args ...any) *resources.Error {
	return resources.Errf(resources.CodeSchemaInvalidValue, format, args...).WithDetail("field", "publicKey")
}

// ParseAccessKey checks one OpenSSH public key line as a tenant registers
// it (03 §4.6): no options, a type from the six of 02 §10.1, a blob that is
// that type's key, an optional comment of at most 100 characters without
// control characters. Errors never quote the key.
func ParseAccessKey(input string) (AccessKey, error) {
	s := strings.TrimSpace(input)
	if strings.ContainsAny(s, "\r\n") {
		return AccessKey{}, keyInvalid("publicKey must be one line")
	}
	m := keyLineRe.FindStringSubmatch(s)
	if m == nil {
		return AccessKey{}, keyInvalid("publicKey must be an OpenSSH public key line: type, base64 data and an optional comment")
	}
	typ, b64, comment := m[1], m[2], strings.TrimSpace(m[3])
	if slices.Contains(rsaTypes, typ) {
		return AccessKey{}, keyInvalid("RSA keys are not accepted").WithDetail("hint", "create an ed25519 key: ssh-keygen -t ed25519")
	}
	if !slices.Contains(resources.AuthorizedKeyTypes, typ) {
		if strings.ContainsAny(typ, "=,\"") {
			return AccessKey{}, keyInvalid("publicKey must not carry options")
		}
		return AccessKey{}, keyInvalid("key type is not one of %s", strings.Join(resources.AuthorizedKeyTypes, ", ")).
			WithDetail("hint", "create an ed25519 key: ssh-keygen -t ed25519")
	}
	line := typ + " " + b64
	if err := resources.CheckPublicKeyLine(line, resources.AuthorizedKeyTypes); err != nil {
		return AccessKey{}, keyInvalid("publicKey %v", err)
	}
	if !utf8.ValidString(comment) || utf8.RuneCountInString(comment) > MaxKeyComment {
		return AccessKey{}, keyInvalid("the comment must be valid text of at most %d characters", MaxKeyComment)
	}
	for _, r := range comment {
		if unicode.IsControl(r) {
			return AccessKey{}, keyInvalid("the comment must not contain control characters")
		}
	}
	return AccessKey{Line: line, Type: typ, Comment: comment}, nil
}

// ---------- the account list ----------

// LockAccessPoints takes the host's access point lock (03 §3.2a, 05 §2.6):
// a transaction-level advisory lock taken after any tenant row lock, by
// every change to the access point's declaration.
func LockAccessPoints(ctx context.Context, tx pgx.Tx, host string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('claudam:access-point:' || $1))`, host)
	return err
}

// AccessPoint is the host's access point that is not purged.
type AccessPoint struct {
	pg.Resource
	Spec resources.AccessPointSpec
}

// LiveAccessPoint reads the host's access point that is not purged (at
// most one, 02 §10).
func LiveAccessPoint(ctx context.Context, q Querier, host string) (AccessPoint, error) {
	var ap AccessPoint
	err := q.QueryRow(ctx, `SELECT name, generation, delivered_generation, spec_bytes, min_schema_revision FROM resources
		WHERE host = $1 AND kind = 'AccessPoint' AND deleted_at IS NULL ORDER BY name LIMIT 1`, host).
		Scan(&ap.Name, &ap.Generation, &ap.DeliveredGeneration, &ap.SpecBytes, &ap.MinSchemaRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return ap, pg.ErrNotFound
	}
	if err != nil {
		return ap, err
	}
	ap.Host, ap.Kind = host, resources.KindAccessPoint
	err = json.Unmarshal(ap.SpecBytes, &ap.Spec)
	return ap, err
}

// PutAccessPoint validates and stores an access point spec; it returns the
// generation and whether it changed.
func PutAccessPoint(ctx context.Context, tx pgx.Tx, host, name string, spec resources.AccessPointSpec) (int64, bool, error) {
	if spec.Accounts == nil {
		spec.Accounts = []resources.AccessAccount{}
	}
	if err := resources.ValidateAccessPoint(name, &spec); err != nil {
		return 0, false, err
	}
	b, err := resources.Canonicalize(spec)
	if err != nil {
		return 0, false, err
	}
	var cur []byte
	err = tx.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'AccessPoint' AND name = $2 AND deleted_at IS NULL`,
		host, name).Scan(&cur)
	switch {
	case err == nil:
		if err := resources.CheckMutability(resources.KindAccessPoint, cur, b); err != nil {
			return 0, false, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, false, err
	}
	return pg.PutResource(ctx, tx, host, resources.KindAccessPoint, name, b, nil)
}

// RecomputeAccounts recomputes the account list of the host's access point
// in tx (03 §3.2a) and stores a new generation when it changed. It takes
// the host's access point lock; the caller kicks the host after commit
// when changed is true.
func RecomputeAccounts(ctx context.Context, tx pgx.Tx, v *vault.Vault, host string) (changed bool, err error) {
	if host == "" {
		return false, nil
	}
	if err := LockAccessPoints(ctx, tx, host); err != nil {
		return false, err
	}
	ap, err := LiveAccessPoint(ctx, tx, host)
	if errors.Is(err, pg.ErrNotFound) {
		return false, nil
	}
	if err != nil || ap.Spec.State != resources.StatePresent {
		return false, err
	}
	accts, err := Accounts(ctx, tx, v, host)
	if err != nil {
		return false, err
	}
	ap.Spec.Accounts = accts
	_, changed, err = PutAccessPoint(ctx, tx, host, ap.Name, ap.Spec)
	return changed, err
}

// Accounts computes the account list of host (03 §3.2a) and makes sure
// every account's two key secrets exist on the host, generating a missing
// access point host key. The caller holds the host's access point lock.
func Accounts(ctx context.Context, tx pgx.Tx, v *vault.Vault, host string) ([]resources.AccessAccount, error) {
	rows, err := tx.Query(ctx, `SELECT t.id, t.access_key, t.work_host_key, t.work_host_key_inc, t.ap_host_key_ct IS NOT NULL
		FROM tenants t JOIN resources r ON r.host = t.host AND r.kind = 'Tenant' AND r.name = t.id AND r.deleted_at IS NULL
		WHERE t.host = $1 AND t.purged_at IS NULL AND t.phase <> 'PendingDeletion' AND r.spec->>'state' = 'Present'
			AND NOT EXISTS(SELECT 1 FROM tenant_terms d WHERE d.tenant_id=t.id AND d.state<>'Active')
            AND t.ever_ready AND t.access_key IS NOT NULL AND t.platform_key_ct IS NOT NULL
			AND t.work_host_key IS NOT NULL AND t.work_host_key_inc = (r.spec->'work'->>'incarnation')::bigint`, host)
	if err != nil {
		return nil, err
	}
	type row struct {
		id, key, hostKey string
		inc              int64
		hasAPKey         bool
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.id, &x.key, &x.hostKey, &x.inc, &x.hasAPKey)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id }) // byte order (02 §10.1)
	out := make([]resources.AccessAccount, 0, len(list))
	for _, x := range list {
		if !x.hasAPKey {
			if _, err := EnsureAccessHostKey(ctx, tx, v, x.id); err != nil {
				return nil, err
			}
		}
		pv, err := ensureKeySecret(ctx, tx, v, host, x.id, colPlatformKey, core.PlatformKeySecretName(x.id))
		if err != nil {
			return nil, err
		}
		hv, err := ensureKeySecret(ctx, tx, v, host, x.id, colAPHostKey, core.AccessHostKeySecretName(x.id))
		if err != nil {
			return nil, err
		}
		out = append(out, resources.AccessAccount{Tenant: x.id, WorkIncarnation: x.inc, WorkHostKey: x.hostKey,
			AuthorizedKeys: []string{x.key},
			PlatformKey:    resources.SecretRef{Name: core.PlatformKeySecretName(x.id), Version: pv},
			HostKey:        resources.SecretRef{Name: core.AccessHostKeySecretName(x.id), Version: hv}})
	}
	return out, nil
}

// Sealed key columns of the tenants row (SealField names).
const (
	colPlatformKey = "platform_key"
	colAPHostKey   = "ap_host_key"
)

// openKey decrypts one of the tenant's sealed private keys. The caller
// clears the result.
func openKey(ctx context.Context, q Querier, v *vault.Vault, id, col string) ([]byte, error) {
	if col != colPlatformKey && col != colAPHostKey && col != colLoginKey {
		return nil, fmt.Errorf("unknown key column %q", col)
	}
	var ct, nonce []byte
	var kid *string
	err := q.QueryRow(ctx, `SELECT `+col+`_ct, `+col+`_nonce, key_id FROM tenants WHERE id = $1`, id).Scan(&ct, &nonce, &kid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pg.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if ct == nil || kid == nil {
		return nil, fmt.Errorf("tenant %s has no stored %s", id, col)
	}
	return secrets.OpenField(v, "tenants", id, col, ct, nonce, *kid)
}

// ensureKeySecret returns the version of the host's secret name holding
// the tenant's key: the newest one not purged and with content, or a new
// version (03 §3.2a: the content never changes, a purged version is never
// revived).
func ensureKeySecret(ctx context.Context, tx pgx.Tx, v *vault.Vault, host, id, col, name string) (int64, error) {
	var have *int64
	if err := tx.QueryRow(ctx, `SELECT max(version) FROM secrets WHERE host = $1 AND name = $2 AND purged_at IS NULL AND length(ciphertext) > 0`,
		host, name).Scan(&have); err != nil {
		return 0, err
	}
	if have != nil {
		return *have, nil
	}
	key, err := openKey(ctx, tx, v, id, col)
	if err != nil {
		return 0, err
	}
	defer clear(key)
	ver, err := NextSecretVersion(ctx, tx, host, name)
	if err != nil {
		return 0, err
	}
	err = secrets.Store(ctx, tx, v, host, name, ver, resources.SecretSSHPrivateKey, resources.SSHPrivateKeyData{PrivateKey: string(key)})
	return ver, err
}

// EnsureAccessHostKey generates the tenant's access point host key if it
// has none (tenants scheduled before 08 rule 5.14). It reports whether it
// generated one.
func EnsureAccessHostKey(ctx context.Context, tx pgx.Tx, v *vault.Vault, id string) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT ap_host_key_ct IS NOT NULL FROM tenants WHERE id = $1`, id).Scan(&has); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, pg.ErrNotFound
		}
		return false, err
	}
	if has {
		return false, nil
	}
	k, err := NewAccessHostKey(id)
	if err != nil {
		return false, err
	}
	defer clear(k.PrivatePEM)
	return true, StoreAccessHostKey(ctx, tx, v, id, k.PrivatePEM)
}

// AccessHostPublicKey is the "<type> <base64>" line of the tenant's
// access point host key ("" if it has none). It reads tenants.ap_host_pub
// (05 §2.3); a row the startup backfill has not reached yet still gets it
// from the sealed private key.
func AccessHostPublicKey(ctx context.Context, q Querier, v *vault.Vault, id string) (string, error) {
	var has bool
	var pub *string
	if err := q.QueryRow(ctx, `SELECT ap_host_key_ct IS NOT NULL, ap_host_pub FROM tenants WHERE id = $1`, id).Scan(&has, &pub); err != nil || !has {
		return "", err
	}
	if pub != nil {
		return *pub, nil
	}
	key, err := openKey(ctx, q, v, id, colAPHostKey)
	if err != nil {
		return "", err
	}
	defer clear(key)
	return hostPublicLine(key)
}

// BackfillAccessHostPublicKeys fills tenants.ap_host_pub for the rows
// that had a sealed access point host key before the column existed
// (migration 10). It runs at startup and returns how many rows it filled.
func BackfillAccessHostPublicKeys(ctx context.Context, db *pg.DB, v *vault.Vault) (int, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id FROM tenants WHERE ap_host_key_ct IS NOT NULL AND ap_host_pub IS NULL ORDER BY id`)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		pub, err := AccessHostPublicKey(ctx, db.Pool, v, id)
		if err != nil {
			return n, fmt.Errorf("tenant %s: %w", id, err)
		}
		tag, err := db.Pool.Exec(ctx, `UPDATE tenants SET ap_host_pub = $2 WHERE id = $1 AND ap_host_key_ct IS NOT NULL AND ap_host_pub IS NULL`, id, pub)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// hostPublicLine derives the "<type> <base64>" public key line of a PEM
// private key.
func hostPublicLine(key []byte) (string, error) {
	priv, err := ssh.ParseRawPrivateKey(key)
	if err != nil {
		return "", errors.New("stored access point host key does not parse")
	}
	if p, ok := priv.(*ed25519.PrivateKey); ok {
		defer clear(*p)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return "", errors.New("stored access point host key is not usable")
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

// ---------- registering a public key ----------

// AccessFields are the access columns of a tenants row.
type AccessFields struct {
	Key            *string
	Comment        *string
	SetAt          *time.Time
	WorkHostKey    *string
	WorkHostKeyInc *int64
	HasPlatformKey bool
	Source         *string // access_key_source; nil means registered
	PrivStored     bool    // a generated login private key is stored
}

// GetAccessFields reads the access columns of a tenant.
func GetAccessFields(ctx context.Context, q Querier, id string) (AccessFields, error) {
	var f AccessFields
	err := q.QueryRow(ctx, `SELECT access_key, access_key_comment, access_key_set_at, work_host_key, work_host_key_inc,
		platform_key_ct IS NOT NULL, access_key_source, access_key_priv_ct IS NOT NULL FROM tenants WHERE id = $1`, id).
		Scan(&f.Key, &f.Comment, &f.SetAt, &f.WorkHostKey, &f.WorkHostKeyInc, &f.HasPlatformKey, &f.Source, &f.PrivStored)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, pg.ErrNotFound
	}
	return f, err
}

// keyRefused refuses key changes on tenants on their way out (03 §4.6).
func keyRefused(t Tenant) error {
	switch t.Phase {
	case PendingDeletion, Deleting, Deleted, Purged:
		return resources.Errf(resources.CodeConflict, "tenant %s is %s", t.ID, t.Phase)
	}
	if t.PurgedAt != nil {
		return resources.Errf(resources.CodeConflict, "tenant %s is purged", t.ID)
	}
	return nil
}

// newKeyRefused also refuses a tenant that is being handed over: a new key
// is for its next owner to make (05 §2.8).
func newKeyRefused(t Tenant) error {
	if err := keyRefused(t); err != nil {
		return err
	}
	if t.Ownership == Transferring {
		return ownershipPending(t)
	}
	return nil
}

// SetAccessKey registers the tenant's public key (03 §4.6). The same key
// again changes nothing but its comment; a new key replaces the old one
// and the host's account list is recomputed in the same transaction,
// after generating the access point host key of a tenant that has none.
func (s *Service) SetAccessKey(ctx context.Context, id string, k AccessKey) error {
	var host string
	var changed bool
	err := s.keyTx(ctx, id, func(tx pgx.Tx, t Tenant) (string, error) {
		fp := k.Fingerprint()
		if err := newKeyRefused(t); err != nil {
			return fp, err
		}
		f, err := GetAccessFields(ctx, tx, id)
		if err != nil {
			return fp, err
		}
		var comment *string
		if k.Comment != "" {
			comment = &k.Comment
		}
		// A key you register is the tenant's own: the source becomes
		// registered and a stored generated private key goes, even when the
		// key is the same (03 §4.6, 08 rule 5.18).
		if f.Key != nil && *f.Key == k.Line {
			_, err := tx.Exec(ctx, `UPDATE tenants SET access_key_comment = $2, access_key_source = 'registered',
				access_key_priv_ct = NULL, access_key_priv_nonce = NULL
				WHERE id = $1 AND (access_key_comment IS DISTINCT FROM $2 OR access_key_source IS DISTINCT FROM 'registered'
					OR access_key_priv_ct IS NOT NULL)`, id, comment)
			return fp, err
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET access_key = $2, access_key_comment = $3, access_key_set_at = $4,
			access_key_source = 'registered', access_key_priv_ct = NULL, access_key_priv_nonce = NULL, updated_at = now() WHERE id = $1`,
			id, k.Line, comment, s.now().UTC()); err != nil {
			return fp, err
		}
		host = t.HostName()
		if host == "" {
			return fp, nil // the scheduler generates the host key
		}
		if _, err := EnsureAccessHostKey(ctx, tx, s.Vault, id); err != nil {
			return fp, err
		}
		changed, err = RecomputeAccounts(ctx, tx, s.Vault, host)
		return fp, err
	})
	if err == nil && changed {
		s.kick(host)
	}
	return err
}

// ClearAccessKey revokes the tenant's public key (03 §4.6); revoking a
// key that was never registered is not an error.
func (s *Service) ClearAccessKey(ctx context.Context, id string) error {
	var host string
	var changed bool
	err := s.keyTx(ctx, id, func(tx pgx.Tx, t Tenant) (string, error) {
		var err error
		host = t.HostName()
		changed, err = s.clearAccessKey(ctx, tx, t)
		return "", err
	})
	if err == nil && changed {
		s.kick(host)
	}
	return err
}

// clearAccessKey drops the key of a locked tenant, with a stored private
// key, and reports whether the host's account list changed.
func (s *Service) clearAccessKey(ctx context.Context, tx pgx.Tx, t Tenant) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE tenants SET access_key = NULL, access_key_comment = NULL, access_key_set_at = NULL,
		access_key_source = NULL, access_key_priv_ct = NULL, access_key_priv_nonce = NULL, updated_at = now()
		WHERE id = $1 AND access_key IS NOT NULL`, t.ID)
	if err != nil || tag.RowsAffected() == 0 || t.Host == nil {
		return false, err
	}
	return RecomputeAccounts(ctx, tx, s.Vault, *t.Host)
}

// ---------- the work VM host key ----------

// StoreWorkHostKey stores the ed25519 host key of the tenant's current
// work VM from its mirrored status (03 §3.2a): when the agent reports
// Ready for the declared work incarnation and the stored key belongs to
// another incarnation. It never clears a stored key. It reports whether
// it stored one.
func StoreWorkHostKey(ctx context.Context, tx pgx.Tx, id, agentPhase string, spec resources.TenantSpec, st resources.TenantStatus) (bool, error) {
	if agentPhase != resources.TenantReady || st.Work == nil || st.Work.Incarnation != spec.Work.Incarnation {
		return false, nil
	}
	var key string
	for _, k := range st.Work.SSHHostKeys {
		if strings.HasPrefix(k, resources.KeyTypeEd25519+" ") && resources.CheckPublicKeyLine(k, []string{resources.KeyTypeEd25519}) == nil {
			key = k
			break
		}
	}
	if key == "" {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE tenants SET work_host_key = $2, work_host_key_inc = $3 WHERE id = $1 AND purged_at IS NULL
		AND work_host_key_inc IS DISTINCT FROM $3`, id, key, spec.Work.Incarnation)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---------- the access view (03 §4.6) ----------

// AccessKeyView is the registered key without its content.
type AccessKeyView struct {
	Type        string    `json:"type"`
	Fingerprint string    `json:"fingerprint"`
	Comment     string    `json:"comment"`
	SetAt       time.Time `json:"setAt"`
	// Source is generated (08 rule 5.18) or registered; PrivateKeyStored
	// says credentials/access-key can return the private key (03 §4.6).
	Source           string `json:"source"`
	PrivateKeyStored bool   `json:"privateKeyStored"`
}

// CheckResult is one account's latest external check.
type CheckResult struct {
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// AccessView is the access object of a tenant's details.
type AccessView struct {
	Key           *AccessKeyView `json:"key"`
	State         string         `json:"state"`
	Reason        string         `json:"reason"`
	Port          *int           `json:"port"`
	Login         *string        `json:"login"`
	KnownHosts    *string        `json:"knownHosts"`
	ExternalCheck *CheckResult   `json:"externalCheck"`
}

// ExternalCheck is hosts.ap_external_check (05 §2.1).
type ExternalCheck struct {
	At       time.Time         `json:"at"`
	Accounts map[string]string `json:"accounts"`
}

// GetExternalCheck reads hosts.ap_external_check (nil if never checked).
func GetExternalCheck(ctx context.Context, q Querier, host string) (*ExternalCheck, error) {
	var b []byte
	err := q.QueryRow(ctx, `SELECT ap_external_check FROM hosts WHERE name = $1`, host).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pg.ErrNotFound
	}
	if err != nil || b == nil {
		return nil, err
	}
	var c ExternalCheck
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// Endpoint renders the tenant's login line and known_hosts line for
// address and port (09 §9.3).
func Endpoint(id, address string, port int, hostKey string) (login, knownHosts string) {
	login = "ssh -p " + strconv.Itoa(port) + " " + id + "@" + address
	if hostKey != "" {
		knownHosts = "[" + address + "]:" + strconv.Itoa(port) + " " + hostKey
	}
	return login, knownHosts
}

// View builds a tenant's access view. agentRev is the schema revision
// the host's agent last reported.
func View(ctx context.Context, q Querier, v *vault.Vault, t Tenant, address string, agentRev int) (AccessView, error) {
	view := AccessView{State: AccessNoKey}
	f, err := GetAccessFields(ctx, q, t.ID)
	if err != nil {
		return view, err
	}
	if f.Key != nil {
		kv := &AccessKeyView{Type: strings.SplitN(*f.Key, " ", 2)[0], Fingerprint: KeyFingerprint(*f.Key)}
		if f.Comment != nil {
			kv.Comment = *f.Comment
		}
		if f.SetAt != nil {
			kv.SetAt = f.SetAt.UTC()
		}
		kv.Source = KeySourceRegistered
		if f.Source != nil && *f.Source == KeySourceGenerated {
			kv.Source = KeySourceGenerated
		}
		kv.PrivateKeyStored = f.PrivStored
		view.Key = kv
	}
	host := t.HostName()
	if host == "" || t.Slot == nil || t.PurgedAt != nil {
		if f.Key != nil {
			view.State = AccessNoAccessPoint
		}
		return view, nil
	}
	ap, err := LiveAccessPoint(ctx, q, host)
	if errors.Is(err, pg.ErrNotFound) || (err == nil && ap.Spec.State != resources.StatePresent) {
		if f.Key != nil {
			view.State = AccessNoAccessPoint
		}
		return view, nil
	}
	if err != nil {
		return view, err
	}
	port := core.AccessPort(ap.Spec.Exposure.BasePort, *t.Slot)
	hk, err := AccessHostPublicKey(ctx, q, v, t.ID)
	if err != nil {
		return view, err
	}
	login, known := Endpoint(t.ID, address, port, hk)
	view.Port, view.Login = &port, &login
	if known != "" {
		view.KnownHosts = &known
	}
	if f.Key == nil {
		return view, nil
	}
	if _, in := ap.Spec.Account(t.ID); !in {
		view.State = resources.AccountInactive
		view.Reason, err = inactiveReason(ctx, q, t, f)
		return view, err
	}
	if ap.MinSchemaRevision > agentRev {
		view.State, view.Reason = resources.AccountPending, AccessAgentTooOld
		return view, nil
	}
	view.State = resources.AccountPending
	var stB []byte
	err = q.QueryRow(ctx, `SELECT status FROM resource_status WHERE host = $1 AND kind = 'AccessPoint' AND name = $2`, host, ap.Name).Scan(&stB)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return view, err
	}
	var st resources.AccessPointStatus
	if stB != nil && json.Unmarshal(stB, &st) == nil {
		for _, a := range st.Accounts {
			if a.Tenant == t.ID {
				view.State, view.Reason = a.State, a.Reason
			}
		}
	}
	if view.State == resources.AccountActive {
		c, err := GetExternalCheck(ctx, q, host)
		if err != nil {
			return view, err
		}
		if c != nil {
			if r, ok := c.Accounts[t.ID]; ok {
				view.ExternalCheck = &CheckResult{Result: r, At: c.At.UTC()}
			}
		}
	}
	return view, nil
}

// AccessStates gives access.state of View for each tenant of list (the
// tenant list's accessState, 03 §4.9) with a few queries for the whole
// list: each host's access point and its status are read once.
// agentRev is the schema revision each host's agent last reported.
func AccessStates(ctx context.Context, q Querier, list []Tenant, agentRev func(host string) int) (map[string]string, error) {
	out := make(map[string]string, len(list))
	if len(list) == 0 {
		return out, nil
	}
	ids := make([]string, len(list))
	for i, t := range list {
		ids[i] = t.ID
	}
	rows, err := q.Query(ctx, `SELECT id FROM tenants WHERE id = ANY($1) AND access_key IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	keyed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	hasKey := make(map[string]bool, len(keyed))
	for _, id := range keyed {
		hasKey[id] = true
	}
	type hostAP struct {
		ap     *AccessPoint // nil: no access point, or not Present
		tooOld bool
		states map[string]string
	}
	hosts := map[string]*hostAP{}
	apOf := func(host string) (*hostAP, error) {
		if h, ok := hosts[host]; ok {
			return h, nil
		}
		h := &hostAP{states: map[string]string{}}
		hosts[host] = h
		ap, err := LiveAccessPoint(ctx, q, host)
		if errors.Is(err, pg.ErrNotFound) || (err == nil && ap.Spec.State != resources.StatePresent) {
			return h, nil
		}
		if err != nil {
			return nil, err
		}
		h.ap, h.tooOld = &ap, ap.MinSchemaRevision > agentRev(host)
		var stB []byte
		err = q.QueryRow(ctx, `SELECT status FROM resource_status WHERE host = $1 AND kind = 'AccessPoint' AND name = $2`, host, ap.Name).Scan(&stB)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		var st resources.AccessPointStatus
		if stB != nil && json.Unmarshal(stB, &st) == nil {
			for _, a := range st.Accounts {
				h.states[a.Tenant] = a.State
			}
		}
		return h, nil
	}
	for _, t := range list {
		noAP := AccessNoKey
		if hasKey[t.ID] {
			noAP = AccessNoAccessPoint
		}
		host := t.HostName()
		if host == "" || t.Slot == nil || t.PurgedAt != nil {
			out[t.ID] = noAP
			continue
		}
		h, err := apOf(host)
		if err != nil {
			return nil, err
		}
		switch _, in := Account(h.ap, t.ID); {
		case h.ap == nil:
			out[t.ID] = noAP
		case !hasKey[t.ID]:
			out[t.ID] = AccessNoKey
		case !in:
			out[t.ID] = resources.AccountInactive
		case h.tooOld:
			out[t.ID] = resources.AccountPending
		default:
			out[t.ID] = resources.AccountPending
			if st, ok := h.states[t.ID]; ok {
				out[t.ID] = st
			}
		}
	}
	return out, nil
}

// Account finds a tenant's account on an access point (false if ap is
// nil).
func Account(ap *AccessPoint, id string) (resources.AccessAccount, bool) {
	if ap == nil {
		return resources.AccessAccount{}, false
	}
	return ap.Spec.Account(id)
}

// inactiveReason is the control-plane reason a tenant with a key has no
// account (03 §4.6), checked in order.
func inactiveReason(ctx context.Context, q Querier, t Tenant, f AccessFields) (string, error) {
	switch t.Phase {
	case PendingDeletion:
		return AccessPendingDeletion, nil
	case Deleting, Deleted, Purged:
		return AccessDeleting, nil
	}
	var state string
	var inc int64
	err := q.QueryRow(ctx, `SELECT spec->>'state', (spec->'work'->>'incarnation')::bigint FROM resources
		WHERE host = $1 AND kind = 'Tenant' AND name = $2 AND deleted_at IS NULL`, t.HostName(), t.ID).Scan(&state, &inc)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessNotDelivered, nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case state != resources.StatePresent:
		return AccessDeleting, nil
	case !t.EverReady:
		return AccessNotDelivered, nil
	case f.WorkHostKey == nil || f.WorkHostKeyInc == nil || *f.WorkHostKeyInc != inc:
		return AccessWaitingForHostKey, nil
	case !f.HasPlatformKey:
		return AccessNoPlatformKey, nil
	}
	return "", nil
}

// ---------- takeover ----------

// ImportAccessPoint records the control-plane side of an access point a
// takeover imported (03 §3.7): its name is never issued again, and the
// accounts' registered key and work VM host key fill the tenants' columns
// that are empty or hold an older work incarnation (the key comment is not
// on the agent). It returns how many tenants got something back.
func ImportAccessPoint(ctx context.Context, tx pgx.Tx, host, name string, specBytes []byte) (int, error) {
	if err := pg.ReserveAccessPointName(ctx, tx, host, name); err != nil {
		return 0, err
	}
	var spec resources.AccessPointSpec
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		return 0, err
	}
	n := 0
	for _, a := range spec.Accounts {
		var restored bool
		if len(a.AuthorizedKeys) > 0 {
			// The agent has no private key: a key brought back counts as
			// registered (03 §3.7).
			tag, err := tx.Exec(ctx, `UPDATE tenants SET access_key = $3, access_key_set_at = now(), access_key_source = 'registered'
				WHERE id = $1 AND host = $2 AND purged_at IS NULL AND access_key IS NULL`, a.Tenant, host, a.AuthorizedKeys[0])
			if err != nil {
				return n, err
			}
			restored = tag.RowsAffected() > 0
		}
		tag, err := tx.Exec(ctx, `UPDATE tenants SET work_host_key = $3, work_host_key_inc = $4 WHERE id = $1 AND host = $2
			AND purged_at IS NULL AND (work_host_key_inc IS NULL OR work_host_key_inc < $4)`, a.Tenant, host, a.WorkHostKey, a.WorkIncarnation)
		if err != nil {
			return n, err
		}
		if restored || tag.RowsAffected() > 0 {
			n++
		}
	}
	return n, nil
}
