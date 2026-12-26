package pg

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// The user portal's settings and its queue of notifications (05 §2.7).

// PortalState is what the portal may know about its settings: which parts
// are there, not what is in them.
type PortalState struct {
	RegistrationOpen bool
	Mail             bool
	Google           bool
}

// PortalState reads the state of the settings.
func (db *DB) PortalState(ctx context.Context) (PortalState, error) {
	var s PortalState
	err := db.Pool.QueryRow(ctx, `SELECT registration_open, smtp_host IS NOT NULL, google_client_id IS NOT NULL FROM portal_settings`).
		Scan(&s.RegistrationOpen, &s.Mail, &s.Google)
	return s, err
}

// Kinds of notifications (mail_outbox.kind, 12 §4).
const (
	NoticeApproved     = "RequestApproved"
	NoticeRejected     = "RequestRejected"
	NoticeDelivered    = "EnvironmentReady"
	NoticeAnnouncement = "Announcement"
)

// NoticeData is mail_outbox.data; which fields are set depends on the
// kind. An announcement is named, not copied: its text is read when the
// mail goes out.
type NoticeData struct {
	Environment  string `json:"environment,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Announcement string `json:"announcement,omitempty"`
}

// Notice is a mail_outbox row with where it goes: a mail to a user about
// something that happened. Data never holds a link, a code or a key.
type Notice struct {
	ID        int64
	UserID    string
	Kind      string
	Data      json.RawMessage
	Attempts  int
	CreatedAt time.Time
	Email     string
	Disabled  bool
}

// UserAudit is an audit record as far as the user it is about may know.
type UserAudit struct {
	ID           int64
	At           time.Time
	Method, Path string
	Status       int
	// Result is request_summary.result.
	Result string
	Source string
}

// UserAudits lists the records of actor before the one numbered before (0:
// from the latest), newest first.
func (db *DB) UserAudits(ctx context.Context, actor string, before int64, limit int) ([]UserAudit, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, at, method, path, result_status, coalesce(request_summary->>'result', ''), source
		FROM audit_log WHERE actor = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`, actor, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[UserAudit])
}

// QueueNotice puts a notification into the outbox, in the transaction of
// what it is about.
func QueueNotice(ctx context.Context, tx pgx.Tx, userID, kind string, data NoticeData, at time.Time) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO mail_outbox (user_id, kind, data, next_at, created_at) VALUES ($1, $2, $3, $4, $4)`, userID, kind, b, at)
	return err
}

// NextNotice is the notification that has been due the longest at now, or
// ErrNotFound.
func (db *DB) NextNotice(ctx context.Context, now time.Time) (Notice, error) {
	var n Notice
	err := db.Pool.QueryRow(ctx, `SELECT m.id, m.user_id, m.kind, m.data, m.attempts, m.created_at, u.email, u.disabled_at IS NOT NULL
		FROM mail_outbox m JOIN users u ON u.id = m.user_id WHERE m.next_at <= $1 ORDER BY m.next_at, m.id LIMIT 1`, now).
		Scan(&n.ID, &n.UserID, &n.Kind, &n.Data, &n.Attempts, &n.CreatedAt, &n.Email, &n.Disabled)
	return n, notFound(err)
}

// DropNotice removes a notification that was sent or given up.
func (db *DB) DropNotice(ctx context.Context, id int64) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM mail_outbox WHERE id = $1`, id)
	return err
}

// DeferNotice counts a failed attempt and sets the time of the next.
func (db *DB) DeferNotice(ctx context.Context, id int64, next time.Time) error {
	_, err := db.Pool.Exec(ctx, `UPDATE mail_outbox SET attempts = attempts + 1, next_at = $2 WHERE id = $1`, id, next)
	return err
}

// PruneNotices gives up on notifications from before cutoff.
func (db *DB) PruneNotices(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM mail_outbox WHERE created_at <= $1`, cutoff)
	return tag.RowsAffected(), err
}
