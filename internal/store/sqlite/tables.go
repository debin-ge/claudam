package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

func nf(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ---------- resources ----------

// Resource is a stored resource row.
type Resource struct {
	Kind       string
	Name       string
	Generation int64
	SpecBytes  []byte
	SpecDigest string
	AcceptedAt string
}

// GetResource reads one resource.
func (tx *Tx) GetResource(kind, name string) (Resource, error) {
	r := Resource{Kind: kind, Name: name}
	err := tx.tx.QueryRow(`SELECT generation, spec_bytes, spec_digest, accepted_at FROM resources WHERE kind = ? AND name = ?`, kind, name).
		Scan(&r.Generation, &r.SpecBytes, &r.SpecDigest, &r.AcceptedAt)
	return r, nf(err)
}

// PutResource inserts or replaces a resource. The spec bytes are stored as
// given; they are never re-serialized (01 §7.3).
func (tx *Tx) PutResource(r Resource) error {
	if r.AcceptedAt == "" {
		r.AcceptedAt = tx.Now()
	}
	_, err := tx.tx.Exec(`INSERT INTO resources (kind, name, generation, spec_bytes, spec_digest, accepted_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, name) DO UPDATE SET generation = excluded.generation, spec_bytes = excluded.spec_bytes,
		spec_digest = excluded.spec_digest, accepted_at = excluded.accepted_at`,
		r.Kind, r.Name, r.Generation, r.SpecBytes, r.SpecDigest, r.AcceptedAt)
	return err
}

// DeleteResource removes a resource with its status and step/health state.
func (tx *Tx) DeleteResource(kind, name string) error {
	for _, q := range []string{
		`DELETE FROM resources WHERE kind = ? AND name = ?`,
		`DELETE FROM status WHERE kind = ? AND name = ?`,
		`DELETE FROM step_state WHERE kind = ? AND name = ?`,
		`DELETE FROM health_state WHERE kind = ? AND name = ?`,
	} {
		if _, err := tx.tx.Exec(q, kind, name); err != nil {
			return err
		}
	}
	return nil
}

// ListResources lists resources, optionally filtered by kind.
func (tx *Tx) ListResources(kind string) ([]Resource, error) {
	q := `SELECT kind, name, generation, spec_bytes, spec_digest, accepted_at FROM resources`
	var args []any
	if kind != "" {
		q += ` WHERE kind = ?`
		args = append(args, kind)
	}
	q += ` ORDER BY kind, name`
	rows, err := tx.tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Resource
	for rows.Next() {
		var r Resource
		if err := rows.Scan(&r.Kind, &r.Name, &r.Generation, &r.SpecBytes, &r.SpecDigest, &r.AcceptedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- status ----------

// Status is a stored status row.
type Status struct {
	Kind               string
	Name               string
	ObservedGeneration int64
	Phase              string
	Body               []byte
	StatusSeq          int64
}

// GetStatus reads one status row.
func (tx *Tx) GetStatus(kind, name string) (Status, error) {
	s := Status{Kind: kind, Name: name}
	var body string
	err := tx.tx.QueryRow(`SELECT observed_generation, phase, body, status_seq FROM status WHERE kind = ? AND name = ?`, kind, name).
		Scan(&s.ObservedGeneration, &s.Phase, &body, &s.StatusSeq)
	s.Body = []byte(body)
	return s, nf(err)
}

// WriteStatus stores a status body when it differs byte-for-byte from the
// stored one, bumping meta.status_seq in the same transaction (05 §3.2).
// It reports whether anything was written.
func (tx *Tx) WriteStatus(kind, name string, observedGeneration int64, phase string, body []byte) (bool, int64, error) {
	old, err := tx.GetStatus(kind, name)
	if err == nil && old.ObservedGeneration == observedGeneration && old.Phase == phase && bytes.Equal(old.Body, body) {
		return false, old.StatusSeq, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return false, 0, err
	}
	seq, err := tx.bump(MetaStatusSeq)
	if err != nil {
		return false, 0, err
	}
	_, err = tx.tx.Exec(`INSERT INTO status (kind, name, observed_generation, phase, body, status_seq) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, name) DO UPDATE SET observed_generation = excluded.observed_generation, phase = excluded.phase,
		body = excluded.body, status_seq = excluded.status_seq`, kind, name, observedGeneration, phase, string(body), seq)
	if err != nil {
		return false, 0, err
	}
	tx.statusWritten = true
	return true, seq, nil
}

// StatusSince returns all status rows with status_seq > since.
func (tx *Tx) StatusSince(since int64) ([]Status, error) {
	rows, err := tx.tx.Query(`SELECT kind, name, observed_generation, phase, body, status_seq FROM status WHERE status_seq > ? ORDER BY status_seq`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Status
	for rows.Next() {
		var s Status
		var body string
		if err := rows.Scan(&s.Kind, &s.Name, &s.ObservedGeneration, &s.Phase, &body, &s.StatusSeq); err != nil {
			return nil, err
		}
		s.Body = []byte(body)
		out = append(out, s)
	}
	return out, rows.Err()
}

// ---------- step_state ----------

// StepState is the internal record of one step condition (05 §3.2).
type StepState struct {
	Kind              string
	Name              string
	Step              string
	InputsDigest      string
	Done              bool
	FailStreak        int
	NextAttemptAtMono int64 // nanoseconds on the process monotonic clock
	LastErrorClass    string
	LastError         string
	// LastDetails are the details of the last failure (JSON, "" for
	// none), written and cleared with LastError (02 §7.2).
	LastDetails string
}

// GetStep reads a step row; a missing row reads as a zero, not-done step.
func (tx *Tx) GetStep(kind, name, step string) (StepState, error) {
	s := StepState{Kind: kind, Name: name, Step: step}
	var done int
	err := tx.tx.QueryRow(`SELECT inputs_digest, done, fail_streak, next_attempt_at_mono, last_error_class, last_error, last_details FROM step_state WHERE kind = ? AND name = ? AND step = ?`,
		kind, name, step).Scan(&s.InputsDigest, &done, &s.FailStreak, &s.NextAttemptAtMono, &s.LastErrorClass, &s.LastError, &s.LastDetails)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	s.Done = done == 1
	return s, err
}

// ListSteps returns all step rows of a resource.
func (tx *Tx) ListSteps(kind, name string) (map[string]StepState, error) {
	rows, err := tx.tx.Query(`SELECT step, inputs_digest, done, fail_streak, next_attempt_at_mono, last_error_class, last_error, last_details FROM step_state WHERE kind = ? AND name = ?`, kind, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]StepState{}
	for rows.Next() {
		s := StepState{Kind: kind, Name: name}
		var done int
		if err := rows.Scan(&s.Step, &s.InputsDigest, &done, &s.FailStreak, &s.NextAttemptAtMono, &s.LastErrorClass, &s.LastError, &s.LastDetails); err != nil {
			return nil, err
		}
		s.Done = done == 1
		out[s.Step] = s
	}
	return out, rows.Err()
}

// PutStep writes a step row.
func (tx *Tx) PutStep(s StepState) error {
	done := 0
	if s.Done {
		done = 1
	}
	_, err := tx.tx.Exec(`INSERT INTO step_state (kind, name, step, inputs_digest, done, fail_streak, next_attempt_at_mono, last_error_class, last_error, last_details)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (kind, name, step) DO UPDATE SET inputs_digest = excluded.inputs_digest,
		done = excluded.done, fail_streak = excluded.fail_streak, next_attempt_at_mono = excluded.next_attempt_at_mono,
		last_error_class = excluded.last_error_class, last_error = excluded.last_error, last_details = excluded.last_details`,
		s.Kind, s.Name, s.Step, s.InputsDigest, done, s.FailStreak, s.NextAttemptAtMono, s.LastErrorClass, s.LastError, s.LastDetails)
	return err
}

// ResetStepTimers clears next_attempt_at_mono for every step: the monotonic
// clock restarts with the process, so a restart allows an immediate retry.
func (tx *Tx) ResetStepTimers() error {
	_, err := tx.tx.Exec(`UPDATE step_state SET next_attempt_at_mono = 0`)
	return err
}

// ---------- work_install ----------

// WorkInstall is one row of work_install (05 §3.2): the progress of one
// install item in one incarnation of a tenant's work VM. The row with an
// empty Item and Revision 0 is the check after the last item.
type WorkInstall struct {
	Tenant       string
	Item         string
	Revision     int64
	Incarnation  int64
	ScriptSHA256 string
	State        string
	Seconds      *int64
	FailStreak   int
	Position     int
}

// ListWorkInstall returns a tenant's rows ordered by position (the check
// row last).
func (tx *Tx) ListWorkInstall(tenant string) ([]WorkInstall, error) {
	rows, err := tx.tx.Query(`SELECT item, revision, incarnation, script_sha256, state, seconds, fail_streak, position
		FROM work_install WHERE tenant = ? ORDER BY item = '', position, item, revision`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkInstall
	for rows.Next() {
		w := WorkInstall{Tenant: tenant}
		var secs sql.NullInt64
		if err := rows.Scan(&w.Item, &w.Revision, &w.Incarnation, &w.ScriptSHA256, &w.State, &secs, &w.FailStreak, &w.Position); err != nil {
			return nil, err
		}
		if secs.Valid {
			v := secs.Int64
			w.Seconds = &v
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// PutWorkInstall writes a row.
func (tx *Tx) PutWorkInstall(w WorkInstall) error {
	var secs any
	if w.Seconds != nil {
		secs = *w.Seconds
	}
	_, err := tx.tx.Exec(`INSERT INTO work_install (tenant, item, revision, incarnation, script_sha256, state, seconds, fail_streak, position)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (tenant, item, revision) DO UPDATE SET incarnation = excluded.incarnation,
		script_sha256 = excluded.script_sha256, state = excluded.state, seconds = excluded.seconds,
		fail_streak = excluded.fail_streak, position = excluded.position`,
		w.Tenant, w.Item, w.Revision, w.Incarnation, w.ScriptSHA256, w.State, secs, w.FailStreak, w.Position)
	return err
}

// DeleteWorkInstallRow removes one row.
func (tx *Tx) DeleteWorkInstallRow(tenant, item string, revision int64) error {
	_, err := tx.tx.Exec(`DELETE FROM work_install WHERE tenant = ? AND item = ? AND revision = ?`, tenant, item, revision)
	return err
}

// DeleteWorkInstall removes all rows of a tenant (purge).
func (tx *Tx) DeleteWorkInstall(tenant string) error {
	_, err := tx.tx.Exec(`DELETE FROM work_install WHERE tenant = ?`, tenant)
	return err
}

// ClearWorkInstallFailures resets the failure counts of a tenant's rows
// (Retry with scope Steps, a new generation; 04 §7.3a).
func (tx *Tx) ClearWorkInstallFailures(tenant string) error {
	_, err := tx.tx.Exec(`UPDATE work_install SET fail_streak = 0 WHERE tenant = ? AND fail_streak != 0`, tenant)
	return err
}

// ---------- health_state ----------

// HealthState is the debounce record of one health item (05 §3.2).
type HealthState struct {
	Kind          string
	Name          string
	Item          string
	OK            bool
	BadStreak     int
	Corrections   []string // RFC 3339 timestamps
	FlappingSince string
	LastDriftAt   string
}

// GetHealth reads a health row; a missing row reads as OK.
func (tx *Tx) GetHealth(kind, name, item string) (HealthState, error) {
	h := HealthState{Kind: kind, Name: name, Item: item, OK: true}
	var ok int
	var corr string
	var flap, drift sql.NullString
	err := tx.tx.QueryRow(`SELECT ok, bad_streak, corrections, flapping_since, last_drift_at FROM health_state WHERE kind = ? AND name = ? AND item = ?`,
		kind, name, item).Scan(&ok, &h.BadStreak, &corr, &flap, &drift)
	if errors.Is(err, sql.ErrNoRows) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	h.OK = ok == 1
	_ = json.Unmarshal([]byte(corr), &h.Corrections)
	h.FlappingSince = flap.String
	h.LastDriftAt = drift.String
	return h, nil
}

// PutHealth writes a health row.
func (tx *Tx) PutHealth(h HealthState) error {
	ok := 0
	if h.OK {
		ok = 1
	}
	if h.Corrections == nil {
		h.Corrections = []string{}
	}
	corr, _ := json.Marshal(h.Corrections)
	_, err := tx.tx.Exec(`INSERT INTO health_state (kind, name, item, ok, bad_streak, corrections, flapping_since, last_drift_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (kind, name, item) DO UPDATE SET ok = excluded.ok, bad_streak = excluded.bad_streak,
		corrections = excluded.corrections, flapping_since = excluded.flapping_since, last_drift_at = excluded.last_drift_at`,
		h.Kind, h.Name, h.Item, ok, h.BadStreak, string(corr), nullStr(h.FlappingSince), nullStr(h.LastDriftAt))
	return err
}

// ListHealth lists health rows of a resource.
func (tx *Tx) ListHealth(kind, name string) ([]HealthState, error) {
	rows, err := tx.tx.Query(`SELECT item FROM health_state WHERE kind = ? AND name = ? ORDER BY item`, kind, name)
	if err != nil {
		return nil, err
	}
	var items []string
	for rows.Next() {
		var it string
		if err := rows.Scan(&it); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var out []HealthState
	for _, it := range items {
		h, err := tx.GetHealth(kind, name, it)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---------- tombstones ----------

// Tombstone marks a purged resource name; kept forever.
type Tombstone struct {
	Kind           string
	Name           string
	LastGeneration int64
	PurgedAt       string
}

// GetTombstone reads a tombstone.
func (tx *Tx) GetTombstone(kind, name string) (Tombstone, error) {
	t := Tombstone{Kind: kind, Name: name}
	err := tx.tx.QueryRow(`SELECT last_generation, purged_at FROM tombstones WHERE kind = ? AND name = ?`, kind, name).Scan(&t.LastGeneration, &t.PurgedAt)
	return t, nf(err)
}

// PutTombstone writes a tombstone.
func (tx *Tx) PutTombstone(kind, name string, lastGen int64) error {
	_, err := tx.tx.Exec(`INSERT INTO tombstones (kind, name, last_generation, purged_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (kind, name) DO UPDATE SET last_generation = excluded.last_generation`, kind, name, lastGen, tx.Now())
	return err
}

// ListTombstones lists all tombstones.
func (tx *Tx) ListTombstones() ([]Tombstone, error) {
	rows, err := tx.tx.Query(`SELECT kind, name, last_generation, purged_at FROM tombstones ORDER BY kind, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tombstone
	for rows.Next() {
		var t Tombstone
		if err := rows.Scan(&t.Kind, &t.Name, &t.LastGeneration, &t.PurgedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------- intents & pve_tasks ----------

// Intent states (05 §3.3).
const (
	IntentPending   = "Pending"
	IntentCommitted = "Committed"
	IntentAborted   = "Aborted"
)

// Intent is a write-ahead record of a PVE write.
type Intent struct {
	ID          int64
	OwnerKind   string
	OwnerName   string
	Op          string
	ObjectType  string
	ObjectID    string
	Incarnation *int64
	State       string
	CreatedAt   string
	ResolvedAt  string
}

// AddIntent inserts a Pending intent and returns its id.
func (tx *Tx) AddIntent(in Intent) (int64, error) {
	var inc any
	if in.Incarnation != nil {
		inc = *in.Incarnation
	}
	res, err := tx.tx.Exec(`INSERT INTO intents (owner_kind, owner_name, op, object_type, object_id, incarnation, state, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.OwnerKind, in.OwnerName, in.Op, in.ObjectType, in.ObjectID, inc, IntentPending, tx.Now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ResolveIntent sets an intent to Committed or Aborted.
func (tx *Tx) ResolveIntent(id int64, state string) error {
	_, err := tx.tx.Exec(`UPDATE intents SET state = ?, resolved_at = ? WHERE id = ?`, state, tx.Now(), id)
	return err
}

func scanIntents(rows *sql.Rows) ([]Intent, error) {
	defer rows.Close()
	var out []Intent
	for rows.Next() {
		var in Intent
		var inc sql.NullInt64
		var res sql.NullString
		if err := rows.Scan(&in.ID, &in.OwnerKind, &in.OwnerName, &in.Op, &in.ObjectType, &in.ObjectID, &inc, &in.State, &in.CreatedAt, &res); err != nil {
			return nil, err
		}
		if inc.Valid {
			v := inc.Int64
			in.Incarnation = &v
		}
		in.ResolvedAt = res.String
		out = append(out, in)
	}
	return out, rows.Err()
}

const intentCols = `id, owner_kind, owner_name, op, object_type, object_id, incarnation, state, created_at, resolved_at`

// IntentsFor returns intents for an object, newest first.
func (tx *Tx) IntentsFor(objectType, objectID string) ([]Intent, error) {
	rows, err := tx.tx.Query(`SELECT `+intentCols+` FROM intents WHERE object_type = ? AND object_id = ? ORDER BY id DESC`, objectType, objectID)
	if err != nil {
		return nil, err
	}
	return scanIntents(rows)
}

// PendingIntents returns all Pending intents, optionally of one owner.
func (tx *Tx) PendingIntents(ownerKind, ownerName string) ([]Intent, error) {
	q := `SELECT ` + intentCols + ` FROM intents WHERE state = 'Pending'`
	var args []any
	if ownerKind != "" {
		q += ` AND owner_kind = ? AND owner_name = ?`
		args = append(args, ownerKind, ownerName)
	}
	rows, err := tx.tx.Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	return scanIntents(rows)
}

// GetIntent reads an intent by id.
func (tx *Tx) GetIntent(id int64) (Intent, error) {
	rows, err := tx.tx.Query(`SELECT `+intentCols+` FROM intents WHERE id = ?`, id)
	if err != nil {
		return Intent{}, err
	}
	l, err := scanIntents(rows)
	if err != nil {
		return Intent{}, err
	}
	if len(l) == 0 {
		return Intent{}, ErrNotFound
	}
	return l[0], nil
}

// OwnsObject reports whether a Pending or Committed intent points at the
// object (01 §4.5 ownership evidence).
func (tx *Tx) OwnsObject(objectType, objectID string) (Intent, bool, error) {
	l, err := tx.IntentsFor(objectType, objectID)
	if err != nil {
		return Intent{}, false, err
	}
	for _, in := range l {
		if in.State == IntentPending || in.State == IntentCommitted {
			return in, true, nil
		}
	}
	return Intent{}, false, nil
}

// Task states.
const (
	TaskRunning = "Running"
	TaskOK      = "OK"
	TaskFailed  = "Failed"
	TaskUnknown = "Unknown"
)

// PVETask is a tracked PVE task.
type PVETask struct {
	UPID       string
	IntentID   int64
	StartedAt  string
	State      string
	ExitStatus string
}

// AddTask records a task UPID for an intent.
func (tx *Tx) AddTask(upid string, intentID int64) error {
	_, err := tx.tx.Exec(`INSERT INTO pve_tasks (upid, intent_id, started_at, state) VALUES (?, ?, ?, ?) ON CONFLICT (upid) DO NOTHING`,
		upid, intentID, tx.Now(), TaskRunning)
	return err
}

// FinishTask records the end of a task.
func (tx *Tx) FinishTask(upid, state, exitStatus string) error {
	_, err := tx.tx.Exec(`UPDATE pve_tasks SET state = ?, exit_status = ? WHERE upid = ?`, state, exitStatus, upid)
	return err
}

// TasksForIntent lists the tasks of an intent.
func (tx *Tx) TasksForIntent(intentID int64) ([]PVETask, error) {
	return tx.queryTasks(`SELECT upid, intent_id, started_at, state, exit_status FROM pve_tasks WHERE intent_id = ? ORDER BY started_at`, intentID)
}

// RunningTasks lists all tasks still Running.
func (tx *Tx) RunningTasks() ([]PVETask, error) {
	return tx.queryTasks(`SELECT upid, intent_id, started_at, state, exit_status FROM pve_tasks WHERE state = 'Running' ORDER BY started_at`)
}

func (tx *Tx) queryTasks(q string, args ...any) ([]PVETask, error) {
	rows, err := tx.tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PVETask
	for rows.Next() {
		var t PVETask
		if err := rows.Scan(&t.UPID, &t.IntentID, &t.StartedAt, &t.State, &t.ExitStatus); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ---------- events ----------

// EventRow is a stored event.
type EventRow struct {
	Seq          int64
	Time         string
	Level        string
	Code         string
	ResourceKind string
	ResourceName string
	Message      string
	Details      json.RawMessage
}

// AppendEvent appends an event, assigning the next event_seq.
func (tx *Tx) AppendEvent(e EventRow) (int64, error) {
	seq, err := tx.bump(MetaEventSeq)
	if err != nil {
		return 0, err
	}
	if e.Time == "" {
		e.Time = tx.Now()
	}
	if len(e.Details) == 0 {
		e.Details = json.RawMessage(`{}`)
	}
	_, err = tx.tx.Exec(`INSERT INTO events (seq, time, level, code, resource_kind, resource_name, message, details) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		seq, e.Time, e.Level, e.Code, e.ResourceKind, e.ResourceName, e.Message, string(e.Details))
	return seq, err
}

// EventsAfter returns up to limit events with seq > after, and the smallest
// retained seq (0 when the table is empty).
func (tx *Tx) EventsAfter(after int64, limit int) ([]EventRow, int64, error) {
	var minSeq sql.NullInt64
	if err := tx.tx.QueryRow(`SELECT MIN(seq) FROM events`).Scan(&minSeq); err != nil {
		return nil, 0, err
	}
	rows, err := tx.tx.Query(`SELECT seq, time, level, code, resource_kind, resource_name, message, details FROM events WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []EventRow
	for rows.Next() {
		var e EventRow
		var d string
		if err := rows.Scan(&e.Seq, &e.Time, &e.Level, &e.Code, &e.ResourceKind, &e.ResourceName, &e.Message, &d); err != nil {
			return nil, 0, err
		}
		e.Details = json.RawMessage(d)
		out = append(out, e)
	}
	return out, minSeq.Int64, rows.Err()
}

// PruneEvents removes events older than the cutoff (retention, 05 §3.4).
func (tx *Tx) PruneEvents(before time.Time) error {
	_, err := tx.tx.Exec(`DELETE FROM events WHERE time < ?`, before.UTC().Format(time.RFC3339Nano))
	return err
}

// ---------- journal, checks, facts, orphans ----------

// Journal appends an execution log line. summary must already be redacted.
func (tx *Tx) Journal(ownerKind, ownerName, op, phase string, ok bool, dur time.Duration, upid, summary string) error {
	o := 0
	if ok {
		o = 1
	}
	_, err := tx.tx.Exec(`INSERT INTO journal (time, owner_kind, owner_name, op, phase, ok, duration_ms, upid, summary) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		tx.Now(), ownerKind, ownerName, op, phase, o, dur.Milliseconds(), upid, summary)
	return err
}

// PruneJournal removes journal rows older than the cutoff.
func (tx *Tx) PruneJournal(before time.Time) error {
	_, err := tx.tx.Exec(`DELETE FROM journal WHERE time < ?`, before.UTC().Format(time.RFC3339Nano))
	return err
}

// AddCheck records a check result, keeping the newest 50 per item.
func (tx *Tx) AddCheck(item, kind, name string, ok bool, details json.RawMessage) error {
	o := 0
	if ok {
		o = 1
	}
	if len(details) == 0 {
		details = json.RawMessage(`{}`)
	}
	if _, err := tx.tx.Exec(`INSERT INTO checks (item, resource_kind, resource_name, time, ok, details) VALUES (?, ?, ?, ?, ?, ?)`,
		item, kind, name, tx.Now(), o, string(details)); err != nil {
		return err
	}
	_, err := tx.tx.Exec(`DELETE FROM checks WHERE item = ? AND resource_kind = ? AND resource_name = ? AND id NOT IN
		(SELECT id FROM checks WHERE item = ? AND resource_kind = ? AND resource_name = ? ORDER BY id DESC LIMIT 50)`,
		item, kind, name, item, kind, name)
	return err
}

// PutFacts stores the latest facts.
func (tx *Tx) PutFacts(body []byte) error {
	_, err := tx.tx.Exec(`INSERT INTO facts (id, collected_at, body) VALUES (1, ?, ?) ON CONFLICT (id) DO UPDATE SET collected_at = excluded.collected_at, body = excluded.body`,
		tx.Now(), string(body))
	return err
}

// GetFacts reads the latest facts.
func (tx *Tx) GetFacts() (string, []byte, error) {
	var at, body string
	err := tx.tx.QueryRow(`SELECT collected_at, body FROM facts WHERE id = 1`).Scan(&at, &body)
	return at, []byte(body), nf(err)
}

// Orphan is a tracked orphan object.
type Orphan struct {
	ObjectType  string
	ObjectID    string
	FirstSeenAt string
	LastSeenAt  string
	Reported    bool
}

// ListOrphans lists tracked orphans.
func (tx *Tx) ListOrphans() ([]Orphan, error) {
	rows, err := tx.tx.Query(`SELECT object_type, object_id, first_seen_at, last_seen_at, reported FROM orphans ORDER BY object_type, object_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Orphan
	for rows.Next() {
		var o Orphan
		var rep int
		if err := rows.Scan(&o.ObjectType, &o.ObjectID, &o.FirstSeenAt, &o.LastSeenAt, &rep); err != nil {
			return nil, err
		}
		o.Reported = rep == 1
		out = append(out, o)
	}
	return out, rows.Err()
}

// UpsertOrphan records an orphan sighting; it reports whether it is new.
func (tx *Tx) UpsertOrphan(objectType, objectID string) (bool, error) {
	res, err := tx.tx.Exec(`UPDATE orphans SET last_seen_at = ? WHERE object_type = ? AND object_id = ?`, tx.Now(), objectType, objectID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return false, nil
	}
	_, err = tx.tx.Exec(`INSERT INTO orphans (object_type, object_id, first_seen_at, last_seen_at, reported) VALUES (?, ?, ?, ?, 1)`,
		objectType, objectID, tx.Now(), tx.Now())
	return err == nil, err
}

// RemoveOrphan forgets an orphan; it reports whether it existed.
func (tx *Tx) RemoveOrphan(objectType, objectID string) (bool, error) {
	res, err := tx.tx.Exec(`DELETE FROM orphans WHERE object_type = ? AND object_id = ?`, objectType, objectID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---------- convenience wrappers on DB ----------

// GetResource reads a resource outside a transaction.
func (db *DB) GetResource(ctx context.Context, kind, name string) (r Resource, err error) {
	err = db.View(ctx, func(tx *Tx) error { r, err = tx.GetResource(kind, name); return err })
	return
}

// GetStatus reads a status outside a transaction.
func (db *DB) GetStatus(ctx context.Context, kind, name string) (s Status, err error) {
	err = db.View(ctx, func(tx *Tx) error { s, err = tx.GetStatus(kind, name); return err })
	return
}

// DeleteHealth drops the health rows of a resource (purged).
func (tx *Tx) DeleteHealth(kind, name string) error {
	_, err := tx.tx.Exec(`DELETE FROM health_state WHERE kind = ? AND name = ?`, kind, name)
	return err
}
