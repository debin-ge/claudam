package sqlite

import (
	"database/sql"
	"errors"
	"time"
)

// ---------- actions ----------

// ActionRow is a stored action (05 §3.3).
type ActionRow struct {
	ID             string
	Kind           string
	TargetKind     string
	TargetName     string
	Body           []byte
	State          string
	Checkpoint     []byte
	AcceptedAtMono int64
	TTLSeconds     int
	Reason         string
	Result         []byte
	AcceptedAt     string
	FinishedAt     string
}

const actionCols = `id, kind, target_kind, target_name, body, state, checkpoint, accepted_at_mono, ttl_seconds, reason, result, accepted_at, finished_at`

func scanAction(sc interface{ Scan(...any) error }) (ActionRow, error) {
	var a ActionRow
	var body, cp, result string
	var fin sql.NullString
	err := sc.Scan(&a.ID, &a.Kind, &a.TargetKind, &a.TargetName, &body, &a.State, &cp, &a.AcceptedAtMono, &a.TTLSeconds, &a.Reason, &result, &a.AcceptedAt, &fin)
	a.Body, a.Checkpoint, a.Result, a.FinishedAt = []byte(body), []byte(cp), []byte(result), fin.String
	return a, err
}

// GetAction reads an action.
func (tx *Tx) GetAction(id string) (ActionRow, error) {
	a, err := scanAction(tx.tx.QueryRow(`SELECT `+actionCols+` FROM actions WHERE id = ?`, id))
	return a, nf(err)
}

// InsertAction stores a new action.
func (tx *Tx) InsertAction(a ActionRow) error {
	if len(a.Checkpoint) == 0 {
		a.Checkpoint = []byte(`{}`)
	}
	if a.AcceptedAt == "" {
		a.AcceptedAt = tx.Now()
	}
	_, err := tx.tx.Exec(`INSERT INTO actions (`+actionCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Kind, a.TargetKind, a.TargetName, string(a.Body), a.State, string(a.Checkpoint), a.AcceptedAtMono, a.TTLSeconds,
		a.Reason, string(a.Result), a.AcceptedAt, nullStr(a.FinishedAt))
	return err
}

// UpdateAction writes state, checkpoint, reason, result and finished_at.
func (tx *Tx) UpdateAction(a ActionRow) error {
	if len(a.Checkpoint) == 0 {
		a.Checkpoint = []byte(`{}`)
	}
	_, err := tx.tx.Exec(`UPDATE actions SET state = ?, checkpoint = ?, reason = ?, result = ?, finished_at = ? WHERE id = ?`,
		a.State, string(a.Checkpoint), a.Reason, string(a.Result), nullStr(a.FinishedAt), a.ID)
	return err
}

// ListActions lists actions filtered by state and target name (both optional).
func (tx *Tx) ListActions(state, targetName string) ([]ActionRow, error) {
	q := `SELECT ` + actionCols + ` FROM actions WHERE 1=1`
	var args []any
	if state != "" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	if targetName != "" {
		q += ` AND target_name = ?`
		args = append(args, targetName)
	}
	rows, err := tx.tx.Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActionRow
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LastFinishedAction returns the newest action of a kind that reached a
// terminal running outcome (Succeeded or Failed), for min-interval checks.
func (tx *Tx) LastFinishedAction(kind string) (ActionRow, error) {
	a, err := scanAction(tx.tx.QueryRow(`SELECT `+actionCols+` FROM actions WHERE kind = ? AND state IN ('Running','Succeeded','Failed') ORDER BY accepted_at DESC LIMIT 1`, kind))
	return a, nf(err)
}

// PruneActions removes finished actions (Succeeded, Failed, Rejected,
// Expired) that finished before the cutoff; Accepted and Running ones stay
// whatever their age (02 §6.2, 05 §3.3).
func (tx *Tx) PruneActions(before time.Time) error {
	_, err := tx.tx.Exec(`DELETE FROM actions WHERE state IN ('Succeeded', 'Failed', 'Rejected', 'Expired')
		AND finished_at IS NOT NULL AND finished_at <> '' AND finished_at < ?`, before.UTC().Format(time.RFC3339))
	return err
}

// ---------- secrets ----------

// SecretRow is an encrypted secret.
type SecretRow struct {
	Name       string
	Version    int64
	Type       string
	Ciphertext []byte
	Nonce      []byte
	KeyID      string
	StoredAt   string
}

// GetSecret reads a secret row.
func (tx *Tx) GetSecret(name string, version int64) (SecretRow, error) {
	s := SecretRow{Name: name, Version: version}
	err := tx.tx.QueryRow(`SELECT type, ciphertext, nonce, key_id, stored_at FROM secrets WHERE name = ? AND version = ?`, name, version).
		Scan(&s.Type, &s.Ciphertext, &s.Nonce, &s.KeyID, &s.StoredAt)
	return s, nf(err)
}

// PutSecret inserts a secret row.
func (tx *Tx) PutSecret(s SecretRow) error {
	if s.StoredAt == "" {
		s.StoredAt = tx.Now()
	}
	_, err := tx.tx.Exec(`INSERT INTO secrets (name, version, type, ciphertext, nonce, key_id, stored_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		s.Name, s.Version, s.Type, s.Ciphertext, s.Nonce, s.KeyID, s.StoredAt)
	return err
}

// DeleteSecret removes one secret version.
func (tx *Tx) DeleteSecret(name string, version int64) error {
	_, err := tx.tx.Exec(`DELETE FROM secrets WHERE name = ? AND version = ?`, name, version)
	return err
}

// DeleteSecretsNotKey removes every secret not encrypted with keyID
// (data key replaced, 05 §3.5). It returns the number removed.
func (tx *Tx) DeleteSecretsNotKey(keyID string) (int64, error) {
	res, err := tx.tx.Exec(`DELETE FROM secrets WHERE key_id <> ?`, keyID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListSecrets lists secret identities (never contents).
func (tx *Tx) ListSecrets() ([]SecretRow, error) {
	rows, err := tx.tx.Query(`SELECT name, version, type, key_id, stored_at FROM secrets ORDER BY name, version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecretRow
	for rows.Next() {
		var s SecretRow
		if err := rows.Scan(&s.Name, &s.Version, &s.Type, &s.KeyID, &s.StoredAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ---------- firewall ----------

// FirewallRow is the single firewall state row (05 §3.3).
type FirewallRow struct {
	State          string
	BaselineDigest string
	BaselineRules  string
	TxID           string
	TxNonce        string
	TxRulesDigest  string
	TxPrevState    string
	LastTxID       string
	LastTxResult   string
	LastTxReason   string
}

// GetFirewall reads the firewall row.
func (tx *Tx) GetFirewall() (FirewallRow, error) {
	var f FirewallRow
	err := tx.tx.QueryRow(`SELECT state, baseline_digest, baseline_rules, tx_id, tx_nonce, tx_rules_digest, tx_prev_state, last_tx_id, last_tx_result, last_tx_reason FROM firewall WHERE id = 1`).
		Scan(&f.State, &f.BaselineDigest, &f.BaselineRules, &f.TxID, &f.TxNonce, &f.TxRulesDigest, &f.TxPrevState, &f.LastTxID, &f.LastTxResult, &f.LastTxReason)
	return f, nf(err)
}

// PutFirewall writes the firewall row.
func (tx *Tx) PutFirewall(f FirewallRow) error {
	_, err := tx.tx.Exec(`UPDATE firewall SET state = ?, baseline_digest = ?, baseline_rules = ?, tx_id = ?, tx_nonce = ?, tx_rules_digest = ?,
		tx_prev_state = ?, last_tx_id = ?, last_tx_result = ?, last_tx_reason = ? WHERE id = 1`,
		f.State, f.BaselineDigest, f.BaselineRules, f.TxID, f.TxNonce, f.TxRulesDigest, f.TxPrevState, f.LastTxID, f.LastTxResult, f.LastTxReason)
	return err
}

// ---------- delete guard ----------

// DeleteGuardRow is one destructive operation start.
type DeleteGuardRow struct {
	AtMono int64
	At     string
	// Run is the monotonic clock run AtMono belongs to ("" = unknown).
	Run    string
	Tenant string
	Kind   string
}

// AddDeleteGuard records a destructive operation start.
func (tx *Tx) AddDeleteGuard(r DeleteGuardRow) error {
	if r.At == "" {
		r.At = tx.Now()
	}
	_, err := tx.tx.Exec(`INSERT INTO delete_guard (at_mono, at, run, tenant, kind) VALUES (?, ?, ?, ?, ?)`, r.AtMono, r.At, r.Run, r.Tenant, r.Kind)
	return err
}

// ListDeleteGuard returns all delete guard rows.
func (tx *Tx) ListDeleteGuard() ([]DeleteGuardRow, error) {
	rows, err := tx.tx.Query(`SELECT at_mono, at, run, tenant, kind FROM delete_guard ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeleteGuardRow
	for rows.Next() {
		var r DeleteGuardRow
		if err := rows.Scan(&r.AtMono, &r.At, &r.Run, &r.Tenant, &r.Kind); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneDeleteGuard removes rows older than the wall-clock cutoff string.
func (tx *Tx) PruneDeleteGuard(beforeWall string) error {
	_, err := tx.tx.Exec(`DELETE FROM delete_guard WHERE at < ?`, beforeWall)
	return err
}

// PruneDeleteGuardOutside removes rows older than the wall-clock cutoff
// unless they belong to run and are at or after sinceMono on its clock.
func (tx *Tx) PruneDeleteGuardOutside(beforeWall, run string, sinceMono int64) error {
	_, err := tx.tx.Exec(`DELETE FROM delete_guard WHERE at < ? AND NOT (run <> '' AND run = ? AND at_mono >= ?)`, beforeWall, run, sinceMono)
	return err
}

// DeleteGrantRow is a bulk-delete allowance.
type DeleteGrantRow struct {
	ID            int64
	GrantedAtMono int64
	GrantedAt     string
	ValidSeconds  int64
	Remaining     int64
	// Tenant limits the grant to one tenant ("" = any).
	Tenant string
	// Run is the monotonic clock run GrantedAtMono belongs to.
	Run string
}

// AddDeleteGrant stores a grant.
func (tx *Tx) AddDeleteGrant(g DeleteGrantRow) error {
	if g.GrantedAt == "" {
		g.GrantedAt = tx.Now()
	}
	_, err := tx.tx.Exec(`INSERT INTO delete_grants (granted_at_mono, granted_at, valid_seconds, remaining, tenant, run) VALUES (?, ?, ?, ?, ?, ?)`,
		g.GrantedAtMono, g.GrantedAt, g.ValidSeconds, g.Remaining, g.Tenant, g.Run)
	return err
}

// ListDeleteGrants lists grants with remaining > 0.
func (tx *Tx) ListDeleteGrants() ([]DeleteGrantRow, error) {
	rows, err := tx.tx.Query(`SELECT id, granted_at_mono, granted_at, valid_seconds, remaining, tenant, run FROM delete_grants WHERE remaining > 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeleteGrantRow
	for rows.Next() {
		var g DeleteGrantRow
		if err := rows.Scan(&g.ID, &g.GrantedAtMono, &g.GrantedAt, &g.ValidSeconds, &g.Remaining, &g.Tenant, &g.Run); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// UseDeleteGrant decrements a grant.
func (tx *Tx) UseDeleteGrant(id int64) error {
	res, err := tx.tx.Exec(`UPDATE delete_grants SET remaining = remaining - 1 WHERE id = ? AND remaining > 0`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("delete grant exhausted")
	}
	return nil
}
