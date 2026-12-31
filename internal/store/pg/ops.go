package pg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"claudam/internal/core"
	"claudam/internal/resources"
)

// ---------- instance ----------

// Instance is the single instance row.
type Instance struct {
	ControllerID   string
	Epoch          int64
	ReadOnlyReason *string
	SchemaVersion  int
	// AgentEpoch is the largest epoch an agent refused this controller
	// with (03 §3.7).
	AgentEpoch int64
}

// GetInstance reads the instance row.
func (db *DB) GetInstance(ctx context.Context) (Instance, error) {
	var in Instance
	err := db.Pool.QueryRow(ctx, `SELECT controller_id, epoch, read_only_reason, schema_version, agent_epoch FROM instance`).
		Scan(&in.ControllerID, &in.Epoch, &in.ReadOnlyReason, &in.SchemaVersion, &in.AgentEpoch)
	return in, notFound(err)
}

// InitInstance inserts the instance row if missing and returns it.
func (db *DB) InitInstance(ctx context.Context, controllerID string, epoch int64) (Instance, error) {
	_, err := db.Pool.Exec(ctx, `INSERT INTO instance (controller_id, epoch, schema_version) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		controllerID, epoch, SchemaVersion())
	if err != nil {
		return Instance{}, err
	}
	return db.GetInstance(ctx)
}

// SetReadOnly sets or clears (reason nil) the read-only reason.
func (db *DB) SetReadOnly(ctx context.Context, reason *string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE instance SET read_only_reason = $1`, reason)
	return err
}

// SetReadOnlyIfWritable sets the read-only reason unless one is set
// already, and reports whether it did.
func (db *DB) SetReadOnlyIfWritable(ctx context.Context, reason string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE instance SET read_only_reason = $1 WHERE read_only_reason IS NULL`, reason)
	return tag.RowsAffected() > 0, err
}

// NoteAgentEpoch remembers an epoch an agent refused this controller with
// (03 §3.7).
func (db *DB) NoteAgentEpoch(ctx context.Context, epoch int64) error {
	_, err := db.Pool.Exec(ctx, `UPDATE instance SET agent_epoch = GREATEST(agent_epoch, $1)`, epoch)
	return err
}

// SetEpoch sets the instance epoch (takeover).
func (db *DB) SetEpoch(ctx context.Context, epoch int64) error {
	_, err := db.Pool.Exec(ctx, `UPDATE instance SET epoch = $1`, epoch)
	return err
}

// ---------- hosts and agents ----------

// Host is a hosts row.
type Host struct {
	Name          string
	HostNumber    int
	Address       string
	SSHPort       int
	SSHHostKeyFPs []string
	PVECertFP     string
	WANBridge     string
	Phase         string
	Cordoned      bool
	EnrollStep    string
	EnrollError   string
	CreatedAt     time.Time
}

// AddHost registers a host and its agent row.
func (db *DB) AddHost(ctx context.Context, h Host, agentPin string) error {
	if h.SSHPort == 0 {
		h.SSHPort = 22
	}
	if h.WANBridge == "" {
		h.WANBridge = "vmbr0"
	}
	if h.SSHHostKeyFPs == nil {
		h.SSHHostKeyFPs = []string{}
	}
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO hosts (name, host_number, address, ssh_port, ssh_host_key_fps, pve_cert_fp, wan_bridge, phase)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			h.Name, h.HostNumber, h.Address, h.SSHPort, h.SSHHostKeyFPs, h.PVECertFP, h.WANBridge, h.Phase); err != nil {
			return uniqueViolation(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agents (host, cert_spki_fp) VALUES ($1, $2)`, h.Name, agentPin); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO slots (host, slot) SELECT $1, g FROM generate_series(1, 240) g`, h.Name)
		return err
	})
}

const hostCols = `name, host_number, host(address), ssh_port, ssh_host_key_fps, pve_cert_fp, wan_bridge, phase, cordoned,
	enroll_step, enroll_error, created_at`

func scanHost(r pgx.Row) (Host, error) {
	var h Host
	err := r.Scan(&h.Name, &h.HostNumber, &h.Address, &h.SSHPort, &h.SSHHostKeyFPs, &h.PVECertFP, &h.WANBridge, &h.Phase,
		&h.Cordoned, &h.EnrollStep, &h.EnrollError, &h.CreatedAt)
	return h, err
}

// GetHost reads a host.
func (db *DB) GetHost(ctx context.Context, name string) (Host, error) {
	h, err := scanHost(db.Pool.QueryRow(ctx, `SELECT `+hostCols+` FROM hosts WHERE name = $1`, name))
	return h, notFound(err)
}

// ListHosts reads all hosts not yet removed, by host number.
func (db *DB) ListHosts(ctx context.Context) ([]Host, error) {
	return ListHosts(ctx, db.Pool)
}

// RowsQuery is implemented by both a connection pool and an open transaction.
type RowsQuery interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// ListHosts also works inside a capacity reservation, without acquiring a second connection.
func ListHosts(ctx context.Context, q RowsQuery) ([]Host, error) {
	rows, err := q.Query(ctx, `SELECT `+hostCols+` FROM hosts WHERE phase <> 'Removed' ORDER BY host_number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Host
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SetHostPhase updates a host's phase.
func (db *DB) SetHostPhase(ctx context.Context, name, phase string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE hosts SET phase = $2, updated_at = now() WHERE name = $1`, name, phase)
	return err
}

// SetEnrollment records enrollment progress: phase, step and error text.
func (db *DB) SetEnrollment(ctx context.Context, name, phase, step, errText string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE hosts SET phase = $2, enroll_step = $3, enroll_error = $4, updated_at = now() WHERE name = $1`,
		name, phase, step, errText)
	return err
}

// BeginEnrollment moves a host into Enrolling unless it is already
// enrolling; it returns false when another enrollment holds it.
func (db *DB) BeginEnrollment(ctx context.Context, name string, allowed []string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE hosts SET phase = 'Enrolling', enroll_step = '', enroll_error = '', updated_at = now()
		WHERE name = $1 AND phase = ANY($2)`, name, allowed)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// InterruptedEnrollment is a host an earlier process left in Enrolling.
type InterruptedEnrollment struct {
	Host string
	Step string
}

// FailInterruptedEnrollments moves every host still in Enrolling into
// EnrollFailed with errText, keeping the step it stopped at (01 §5.1). An
// enrollment runs only inside the claudam-control process that started it, so
// at startup any Enrolling host is left over from an earlier process.
func (db *DB) FailInterruptedEnrollments(ctx context.Context, errText string) ([]InterruptedEnrollment, error) {
	rows, err := db.Pool.Query(ctx, `UPDATE hosts SET phase = 'EnrollFailed', enroll_error = $1, updated_at = now()
		WHERE phase = 'Enrolling' RETURNING name, enroll_step`, errText)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (InterruptedEnrollment, error) {
		var x InterruptedEnrollment
		err := r.Scan(&x.Host, &x.Step)
		return x, err
	})
}

// ErrExists is returned when a unique key is taken.
var ErrExists = errors.New("already exists")

func uniqueViolation(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return fmt.Errorf("%w: %s", ErrExists, pe.ConstraintName)
	}
	return err
}

// Agent is an agents row.
type Agent struct {
	Host               string
	CertPin            string
	Version            string
	SchemaRevision     int
	StoreID            string
	StatusSeq          int64
	EventSeq           int64
	LastContactAt      *time.Time
	BootID             string
	WriteBlockedReason *string
	// Certificate renewal (03 §3.6).
	CertNotAfter   *time.Time
	NextCertPin    string
	ControllerPins []string
}

// GetAgent reads an agent row.
func (db *DB) GetAgent(ctx context.Context, host string) (Agent, error) {
	var a Agent
	err := db.Pool.QueryRow(ctx, `SELECT host, cert_spki_fp, version, schema_revision, store_id, status_seq, event_seq, last_contact_at, boot_id, write_blocked_reason,
		cert_not_after, next_cert_spki_fp, controller_pins
		FROM agents WHERE host = $1`, host).Scan(&a.Host, &a.CertPin, &a.Version, &a.SchemaRevision, &a.StoreID, &a.StatusSeq, &a.EventSeq,
		&a.LastContactAt, &a.BootID, &a.WriteBlockedReason, &a.CertNotAfter, &a.NextCertPin, &a.ControllerPins)
	return a, notFound(err)
}

// ListAgentHosts lists hosts the sync talks to: enrolled (pinned) and not
// in the middle of enrollment or removed.
func (db *DB) ListAgentHosts(ctx context.Context) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT a.host FROM agents a JOIN hosts h ON h.name = a.host
		WHERE a.cert_spki_fp <> '' AND h.phase NOT IN ('Registered', 'Enrolling', 'EnrollFailed', 'Removed') ORDER BY a.host`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// UpdateAgentInfo records the result of GET /v1/info.
func (db *DB) UpdateAgentInfo(ctx context.Context, host, version string, schemaRevision int, bootID string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET version = $2, schema_revision = $3, boot_id = $4, last_contact_at = now() WHERE host = $1`,
		host, version, schemaRevision, bootID)
	return err
}

// TouchAgent records contact.
func (db *DB) TouchAgent(ctx context.Context, host string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET last_contact_at = now() WHERE host = $1`, host)
	return err
}

// SetControllerPins records the controller pins an agent accepts (03 §3.6).
func (db *DB) SetControllerPins(ctx context.Context, host string, pins []string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET controller_pins = $2 WHERE host = $1`, host, pins)
	return err
}

// SetAgentPin replaces the pinned agent certificate (renewal, enrollment).
func (db *DB) SetAgentPin(ctx context.Context, host, pin string, notAfter time.Time) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET cert_spki_fp = $2, cert_not_after = $3, next_cert_spki_fp = '' WHERE host = $1`, host, pin, notAfter)
	return err
}

// SetWriteBlocked sets or clears a host write block.
func (db *DB) SetWriteBlocked(ctx context.Context, host string, reason *string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET write_blocked_reason = $2 WHERE host = $1`, host, reason)
	return err
}

// SetReconcileResult records a reconciliation outcome.
func (db *DB) SetReconcileResult(ctx context.Context, host, result string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET last_reconcile_at = now(), last_reconcile_result = $2 WHERE host = $1`, host, result)
	return err
}

// ResetForReseed handles a changed agent store id (03 §3.5): cursors reset,
// actions without a result become Lost, everything is marked undelivered.
func (db *DB) ResetForReseed(ctx context.Context, host, newStoreID string) (lost int64, err error) {
	err = db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE agents SET store_id = $2, status_seq = 0, event_seq = 0 WHERE host = $1`, host, newStoreID); err != nil {
			return err
		}
		ct, err := tx.Exec(ctx, `UPDATE actions SET state = 'Lost', reason = 'agent store changed', finished_at = now()
			WHERE host = $1 AND state IN ('Accepted', 'Running')`, host)
		if err != nil {
			return err
		}
		lost = ct.RowsAffected()
		if _, err := tx.Exec(ctx, `UPDATE resources SET delivered_generation = 0 WHERE host = $1 AND deleted_at IS NULL`, host); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE secrets SET delivered = false WHERE host = $1 AND purged_at IS NULL`, host)
		return err
	})
	return
}

// AdoptStoreID records the store id of a first contact.
func (db *DB) AdoptStoreID(ctx context.Context, host, storeID string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE agents SET store_id = $2 WHERE host = $1`, host, storeID)
	return err
}

// ---------- resources ----------

// Resource is a resources row.
type Resource struct {
	Host, Kind, Name    string
	Generation          int64
	SpecBytes           []byte
	SpecDigest          string
	MinSchemaRevision   int
	DeliveredGeneration int64
	DeletedAt           *time.Time
	// HeldReason is set while a takeover holds the resource back (03 §3.7).
	HeldReason *string
}

const resourceCols = `host, kind, name, generation, spec_bytes, spec_digest, min_schema_revision, delivered_generation, deleted_at, held_reason`

func scanResource(row pgx.Row) (Resource, error) {
	var r Resource
	err := row.Scan(&r.Host, &r.Kind, &r.Name, &r.Generation, &r.SpecBytes, &r.SpecDigest, &r.MinSchemaRevision, &r.DeliveredGeneration, &r.DeletedAt, &r.HeldReason)
	return r, err
}

// PutResource stores a new desired spec in tx: the generation goes up by
// one unless the canonical bytes are unchanged, and history is appended
// (05 §2.6). spec must already be canonical. The agent revision it needs
// follows from the kind and spec (resources.MinSchemaRevision, 03 §3.2a).
func PutResource(ctx context.Context, tx pgx.Tx, host, kind, name string, spec []byte, requestID *int64) (int64, bool, error) {
	if !resources.IsCanonical(spec) {
		return 0, false, errors.New("spec bytes are not canonical")
	}
	digest := resources.Digest(spec)
	minRev := resources.MinSchemaRevision(kind, spec)
	var cur Resource
	cur, err := scanResource(tx.QueryRow(ctx, `SELECT `+resourceCols+` FROM resources WHERE host = $1 AND kind = $2 AND name = $3 FOR UPDATE`, host, kind, name))
	gen := int64(1)
	switch {
	case err == nil:
		if cur.DeletedAt != nil {
			return 0, false, errors.New("resource was purged; names are not reused")
		}
		if bytes.Equal(cur.SpecBytes, spec) {
			return cur.Generation, false, nil
		}
		gen = cur.Generation + 1
		_, err = tx.Exec(ctx, `UPDATE resources SET generation = $4, spec = $5, spec_bytes = $6, spec_digest = $7, min_schema_revision = $8, updated_at = now()
			WHERE host = $1 AND kind = $2 AND name = $3`, host, kind, name, gen, json.RawMessage(spec), spec, digest, minRev)
	case errors.Is(err, pgx.ErrNoRows):
		_, err = tx.Exec(ctx, `INSERT INTO resources (host, kind, name, generation, spec, spec_bytes, spec_digest, min_schema_revision)
			VALUES ($1, $2, $3, 1, $4, $5, $6, $7)`, host, kind, name, json.RawMessage(spec), spec, digest, minRev)
	}
	if err != nil {
		return 0, false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO resource_history (host, kind, name, generation, spec_bytes, spec_digest, changed_by_request) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		host, kind, name, gen, spec, digest, requestID)
	return gen, true, err
}

// ImportResource writes a resource exactly as the agent holds it
// (takeover, 01 §7.1): bytes, digest and generation are taken verbatim.
func ImportResource(ctx context.Context, tx pgx.Tx, host, kind, name string, gen int64, spec []byte, digest string) error {
	if resources.Digest(spec) != digest {
		return errors.New("imported spec does not match its digest")
	}
	_, err := tx.Exec(ctx, `INSERT INTO resources (host, kind, name, generation, spec, spec_bytes, spec_digest, delivered_generation, min_schema_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $4, $8)
		ON CONFLICT (host, kind, name) DO UPDATE SET generation = $4, spec = $5, spec_bytes = $6, spec_digest = $7, delivered_generation = $4,
			min_schema_revision = $8, deleted_at = NULL, held_reason = NULL, updated_at = now()`,
		host, kind, name, gen, json.RawMessage(spec), spec, digest, resources.MinSchemaRevision(kind, spec))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO resource_history (host, kind, name, generation, spec_bytes, spec_digest) VALUES ($1, $2, $3, $4, $5, $6)`,
		host, kind, name, gen, spec, digest)
	return err
}

// GetResource reads a resource.
func (db *DB) GetResource(ctx context.Context, host, kind, name string) (Resource, error) {
	r, err := scanResource(db.Pool.QueryRow(ctx, `SELECT `+resourceCols+` FROM resources WHERE host = $1 AND kind = $2 AND name = $3`, host, kind, name))
	return r, notFound(err)
}

// ListResources lists a host's resources (including purged ones).
func (db *DB) ListResources(ctx context.Context, host string) ([]Resource, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+resourceCols+` FROM resources WHERE host = $1 ORDER BY kind, name`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Resource
	for rows.Next() {
		r, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// KindOrder ranks kinds for delivery: HostConfig, Template, Tenant, others.
func KindOrder(kind string) int {
	switch kind {
	case resources.KindHostConfig:
		return 0
	case resources.KindTemplate:
		return 1
	case resources.KindTenant:
		return 2
	}
	return 3
}

// Undelivered lists resources waiting for delivery, in delivery order:
// HostConfig, Template, Tenant; a Template set Absent goes after the
// tenants so a tenant switching away from it lands first (03 §3.5).
func (db *DB) Undelivered(ctx context.Context, host string) ([]Resource, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+resourceCols+` FROM resources WHERE host = $1 AND delivered_generation < generation AND deleted_at IS NULL
		AND held_reason IS NULL
		ORDER BY CASE WHEN kind = 'HostConfig' THEN 0
			WHEN kind = 'Template' AND spec->>'state' = 'Absent' THEN 3
			WHEN kind = 'Template' THEN 1 WHEN kind = 'Tenant' THEN 2 ELSE 4 END, name`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Resource
	for rows.Next() {
		r, err := scanResource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkDelivered records that the agent holds generation gen.
func (db *DB) MarkDelivered(ctx context.Context, host, kind, name string, gen int64) error {
	_, err := db.Pool.Exec(ctx, `UPDATE resources SET delivered_generation = GREATEST(delivered_generation, $4) WHERE host = $1 AND kind = $2 AND name = $3`,
		host, kind, name, gen)
	return err
}

// MarkPurged records that the agent removed the resource (tombstone).
func (db *DB) MarkPurged(ctx context.Context, host, kind, name string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE resources SET deleted_at = COALESCE(deleted_at, now()) WHERE host = $1 AND kind = $2 AND name = $3`, host, kind, name)
	return err
}

// ---------- status mirror ----------

// StatusItem is one status reported by the agent.
type StatusItem struct {
	Kind, Name         string
	Generation         int64
	StatusSeq          int64
	ObservedGeneration int64
	Phase              string
	Status             json.RawMessage
}

// ApplyStatusBatch stores a long-poll batch and advances the cursor in one
// transaction (05 §2.6). beforeCommit runs inside the transaction (fault
// point and control-plane phase derivation).
func (db *DB) ApplyStatusBatch(ctx context.Context, host, storeID string, seq int64, items []StatusItem, beforeCommit func(tx pgx.Tx) error) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		var cur string
		if err := tx.QueryRow(ctx, `SELECT store_id FROM agents WHERE host = $1 FOR UPDATE`, host).Scan(&cur); err != nil {
			return err
		}
		if cur != storeID {
			return errors.New("agent store changed during the batch")
		}
		for _, it := range items {
			// A row left by another store is replaced whatever its
			// sequence; within one store only a newer status wins (03 §3.5).
			if _, err := tx.Exec(ctx, `INSERT INTO resource_status (host, kind, name, observed_generation, phase, status, status_seq, store_id, received_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
				ON CONFLICT (host, kind, name) DO UPDATE SET observed_generation = $4, phase = $5, status = $6, status_seq = $7, store_id = $8, received_at = now()
				WHERE resource_status.store_id <> $8 OR resource_status.status_seq < $7`,
				host, it.Kind, it.Name, it.ObservedGeneration, it.Phase, it.Status, it.StatusSeq, storeID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE agents SET status_seq = GREATEST(status_seq, $2), last_contact_at = now() WHERE host = $1`, host, seq); err != nil {
			return err
		}
		if beforeCommit != nil {
			return beforeCommit(tx)
		}
		return nil
	})
}

// ResourceStatus is a resource_status row.
type ResourceStatus struct {
	ObservedGeneration int64
	Phase              string
	Status             json.RawMessage
	StatusSeq          int64
}

// GetStatus reads the status mirror of a resource.
func (db *DB) GetStatus(ctx context.Context, host, kind, name string) (ResourceStatus, error) {
	var s ResourceStatus
	err := db.Pool.QueryRow(ctx, `SELECT observed_generation, phase, status, status_seq FROM resource_status WHERE host = $1 AND kind = $2 AND name = $3`,
		host, kind, name).Scan(&s.ObservedGeneration, &s.Phase, &s.Status, &s.StatusSeq)
	return s, notFound(err)
}

// ---------- secrets ----------

// Secret is a secrets row (ciphertext under the master key).
type Secret struct {
	Host, Name string
	Version    int64
	Type       string
	Ciphertext []byte
	Nonce      []byte
	KeyID      string
	Delivered  bool
}

// PutSecret inserts a secret version in tx.
func PutSecret(ctx context.Context, tx pgx.Tx, s Secret) error {
	_, err := tx.Exec(ctx, `INSERT INTO secrets (host, name, version, type, ciphertext, nonce, key_id) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.Host, s.Name, s.Version, s.Type, s.Ciphertext, s.Nonce, s.KeyID)
	return err
}

// UndeliveredSecrets lists secrets to send.
func (db *DB) UndeliveredSecrets(ctx context.Context, host string) ([]Secret, error) {
	rows, err := db.Pool.Query(ctx, `SELECT host, name, version, type, ciphertext, nonce, key_id, delivered FROM secrets
		WHERE host = $1 AND NOT delivered AND purged_at IS NULL ORDER BY name, version`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Secret, error) {
		var s Secret
		err := r.Scan(&s.Host, &s.Name, &s.Version, &s.Type, &s.Ciphertext, &s.Nonce, &s.KeyID, &s.Delivered)
		return s, err
	})
}

// MarkSecretDelivered records delivery.
func (db *DB) MarkSecretDelivered(ctx context.Context, host, name string, version int64) error {
	_, err := db.Pool.Exec(ctx, `UPDATE secrets SET delivered = true WHERE host = $1 AND name = $2 AND version = $3`, host, name, version)
	return err
}

// ---------- actions ----------

// Action is an actions row.
type Action struct {
	ID, Host, Kind, TargetKind, TargetName string
	Body                                   json.RawMessage
	State, Reason                          string
	ExpiresAt                              time.Time
}

// InsertAction stores a new action in state Pending.
func InsertAction(ctx context.Context, tx pgx.Tx, a Action, requestID *int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO actions (id, host, kind, target_kind, target_name, body, state, expires_at, request_id)
		VALUES ($1, $2, $3, $4, $5, $6, 'Pending', $7, $8)`, a.ID, a.Host, a.Kind, a.TargetKind, a.TargetName, a.Body, a.ExpiresAt, requestID)
	return err
}

// PendingActions lists actions not yet sent.
func (db *DB) PendingActions(ctx context.Context, host string) ([]Action, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, host, kind, target_kind, target_name, body, state, reason, expires_at FROM actions
		WHERE host = $1 AND state = 'Pending' ORDER BY id`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Action, error) {
		var a Action
		err := r.Scan(&a.ID, &a.Host, &a.Kind, &a.TargetKind, &a.TargetName, &a.Body, &a.State, &a.Reason, &a.ExpiresAt)
		return a, err
	})
}

// OpenActions lists actions the agent accepted but that have no result.
func (db *DB) OpenActions(ctx context.Context, host string) ([]Action, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, host, kind, target_kind, target_name, body, state, reason, expires_at FROM actions
		WHERE host = $1 AND state IN ('Accepted', 'Running') ORDER BY id`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Action, error) {
		var a Action
		err := r.Scan(&a.ID, &a.Host, &a.Kind, &a.TargetKind, &a.TargetName, &a.Body, &a.State, &a.Reason, &a.ExpiresAt)
		return a, err
	})
}

// UpdateActionState mirrors the agent's record. It changes only an action
// sent to host: an agent never changes another host's actions (03 §2.5).
func (db *DB) UpdateActionState(ctx context.Context, host, id, state, reason string, result json.RawMessage) error {
	final := state == resources.ActionSucceeded || state == resources.ActionFailed || state == resources.ActionRejected ||
		state == resources.ActionExpired || state == resources.ActionLost
	if len(result) == 0 {
		result = nil
	}
	_, err := db.Pool.Exec(ctx, `UPDATE actions SET state = $2, reason = $3, result = COALESCE($4, result),
		finished_at = CASE WHEN $5 THEN COALESCE(finished_at, now()) ELSE finished_at END WHERE id = $1 AND host = $6`, id, state, reason, result, final, host)
	return err
}

// GetAction reads an action.
func (db *DB) GetAction(ctx context.Context, id string) (Action, json.RawMessage, error) {
	var a Action
	var result json.RawMessage
	err := db.Pool.QueryRow(ctx, `SELECT id, host, kind, target_kind, target_name, body, state, reason, expires_at, result FROM actions WHERE id = $1`, id).
		Scan(&a.ID, &a.Host, &a.Kind, &a.TargetKind, &a.TargetName, &a.Body, &a.State, &a.Reason, &a.ExpiresAt, &result)
	return a, result, notFound(err)
}

// ---------- events and audit ----------

// Event is an events row.
type Event struct {
	ID           int64
	Host         *string
	AgentSeq     *int64
	StoreID      *string
	Time         time.Time
	Level, Code  string
	ResourceKind string
	ResourceName string
	Message      string
	Details      json.RawMessage
	// AcknowledgedAt is when the owner marked it seen (03 §4.9).
	AcknowledgedAt *time.Time
}

// ImportAgentEvents stores pulled agent events and advances the event
// cursor in one transaction; duplicates are ignored.
func (db *DB) ImportAgentEvents(ctx context.Context, host, storeID string, evs []Event, lastSeq int64) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		for _, e := range evs {
			if _, err := tx.Exec(ctx, `INSERT INTO events (host, agent_seq, store_id, time, level, code, resource_kind, resource_name, message, details)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
				host, e.AgentSeq, storeID, e.Time, e.Level, e.Code, e.ResourceKind, e.ResourceName, e.Message, e.Details); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE agents SET event_seq = GREATEST(event_seq, $2) WHERE host = $1 AND store_id = $3`, host, lastSeq, storeID)
		return err
	})
}

// AddEvent stores a control-plane event.
func (db *DB) AddEvent(ctx context.Context, host *string, level, code, kind, name, msg string, details any) error {
	return AddEventTx(ctx, db.Pool, host, level, code, kind, name, msg, details)
}

// Execer is a pool or a transaction.
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// AddEventTx stores a control-plane event with q, a transaction when the
// event must commit or roll back with the change it records.
func AddEventTx(ctx context.Context, q Execer, host *string, level, code, kind, name, msg string, details any) error {
	var d []byte
	if details != nil {
		var err error
		if d, err = json.Marshal(details); err != nil {
			return err
		}
	}
	_, err := q.Exec(ctx, `INSERT INTO events (host, time, level, code, resource_kind, resource_name, message, details) VALUES ($1, now(), $2, $3, $4, $5, $6, $7)`,
		host, level, code, kind, name, msg, d)
	return err
}

// ListEvents returns events after id, optionally filtered.
func (db *DB) ListEvents(ctx context.Context, after int64, limit int, level, host, resource string) ([]Event, error) {
	return db.QueryEvents(ctx, EventQuery{After: after, Limit: limit, Level: level, Host: host, Resource: resource})
}

// EventQuery selects events (03 §4.2, §4.9). Without Desc they come by id
// after After; with Desc newest first by event time, then id, before the
// cursor position (BeforeTime, BeforeID) when it is set.
type EventQuery struct {
	Level, Host, Resource, Code string
	// Since keeps events whose time is after it.
	Since *time.Time
	// Acknowledged keeps only events marked seen (true) or not (false).
	Acknowledged *bool
	Limit        int

	After int64

	Desc       bool
	BeforeTime *time.Time
	BeforeID   int64
}

// QueryEvents lists events; Limit is at most 1000, 200 by default.
func (db *DB) QueryEvents(ctx context.Context, q EventQuery) ([]Event, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	where := `($1 = '' OR level = $1) AND ($2 = '' OR host = $2) AND ($3 = '' OR resource_name = $3) AND ($4 = '' OR code = $4)
		AND ($5::timestamptz IS NULL OR time > $5) AND ($7::boolean IS NULL OR (acknowledged_at IS NOT NULL) = $7)`
	args := []any{q.Level, q.Host, q.Resource, q.Code, q.Since, q.Limit, q.Acknowledged}
	var sql string
	if q.Desc {
		sql = where + ` AND ($8::timestamptz IS NULL OR (time, id) < ($8, $9)) ORDER BY time DESC, id DESC LIMIT $6`
		args = append(args, q.BeforeTime, q.BeforeID)
	} else {
		sql = where + ` AND id > $8 ORDER BY id LIMIT $6`
		args = append(args, q.After)
	}
	rows, err := db.Pool.Query(ctx, `SELECT id, host, agent_seq, store_id, time, level, code, resource_kind, resource_name, message, details, acknowledged_at
		FROM events WHERE `+sql, args...)
	if err != nil {
		return nil, err
	}
	return collectEvents(rows)
}

// RecentEvents returns up to limit events of a level since a time, newest
// first by event time (03 §4.2). Ids do not order them: agent events are
// imported in batches after a disconnection, behind newer control-plane
// events.
func (db *DB) RecentEvents(ctx context.Context, level string, since time.Time, limit int) ([]Event, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, host, agent_seq, store_id, time, level, code, resource_kind, resource_name, message, details, acknowledged_at FROM events
		WHERE level = $1 AND time > $2 ORDER BY time DESC, id DESC LIMIT $3`, level, since, limit)
	if err != nil {
		return nil, err
	}
	return collectEvents(rows)
}

// PruneEvents deletes up to batch events older than before (retention,
// 05 §2.5) and returns how many it deleted.
func (db *DB) PruneEvents(ctx context.Context, before time.Time, batch int) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM events WHERE id IN (SELECT id FROM events WHERE time < $1 LIMIT $2)`, before, batch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func collectEvents(rows pgx.Rows) ([]Event, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var e Event
		err := r.Scan(&e.ID, &e.Host, &e.AgentSeq, &e.StoreID, &e.Time, &e.Level, &e.Code, &e.ResourceKind, &e.ResourceName, &e.Message, &e.Details, &e.AcknowledgedAt)
		return e, err
	})
}

// Audit is an audit_log row.
type Audit struct {
	Method, Path           string
	TargetKind, TargetName string
	RequestDigest          string
	RequestSummary         json.RawMessage
	ResultStatus           int
	ErrorCode              *string
	// Actor is "token", "session:<id>" or, for the portal, "user:<id>"
	// (05 §2.5); empty for a failed login.
	Actor string
	// Source is the request's source address, or "local" on a local Host
	// name (03 §4.9).
	Source string
}

// AddAudit appends an audit record and returns its id.
func (db *DB) AddAudit(ctx context.Context, a Audit) (int64, error) { return addAudit(ctx, db.Pool, a) }

// AddAuditTx appends an audit record in the transaction of the change it
// records: neither is there without the other (05 §2.7).
func AddAuditTx(ctx context.Context, tx pgx.Tx, a Audit) error {
	_, err := addAudit(ctx, tx, a)
	return err
}

func addAudit(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, a Audit) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `INSERT INTO audit_log (method, path, target_kind, target_name, request_digest, request_summary, result_status, error_code, actor, source)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		a.Method, a.Path, a.TargetKind, a.TargetName, a.RequestDigest, a.RequestSummary, a.ResultStatus, a.ErrorCode, a.Actor, a.Source).Scan(&id)
	return id, err
}

// ---------- access point names ----------

// ReserveAccessPointName moves hosts.ap_next_seq past the sequence number
// of an access point name ap-<n> the agent holds or has purged, so the
// name is never issued again (03 §3.7). Other names are ignored.
func ReserveAccessPointName(ctx context.Context, tx pgx.Tx, host, name string) error {
	if !core.ValidAccessPointName(name) {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(name, "ap-"))
	if err != nil {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE hosts SET ap_next_seq = GREATEST(ap_next_seq, $2) WHERE name = $1`, host, n+1)
	return err
}

// AckEvents marks events seen (03 §4.9): ones already marked keep their
// time, unknown ids are skipped. It returns how many it marked now.
func (db *DB) AckEvents(ctx context.Context, ids []int64, at time.Time) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE events SET acknowledged_at = $2 WHERE id = ANY($1) AND acknowledged_at IS NULL`, ids, at)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
