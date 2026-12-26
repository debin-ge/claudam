package pg

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Announcement is an announcements row: plain text the operator shows to
// every user from StartsAt until EndsAt (05 §2.7).
type Announcement struct {
	ID                   string
	Title, Body          string
	StartsAt             time.Time
	EndsAt               *time.Time
	CreatedAt, UpdatedAt time.Time
}

const announcementCols = `id, title, body, starts_at, ends_at, created_at, updated_at`

func scanAnnouncement(r pgx.Row) (Announcement, error) {
	var a Announcement
	err := r.Scan(&a.ID, &a.Title, &a.Body, &a.StartsAt, &a.EndsAt, &a.CreatedAt, &a.UpdatedAt)
	return a, notFound(err)
}

func (db *DB) announcements(ctx context.Context, where string, args ...any) ([]Announcement, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+announcementCols+` FROM announcements `+where+` ORDER BY starts_at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Announcement, error) { return scanAnnouncement(r) })
}

// Announcements lists all of them, the latest start first.
func (db *DB) Announcements(ctx context.Context) ([]Announcement, error) {
	return db.announcements(ctx, "")
}

// CurrentAnnouncements lists the ones to show at now.
func (db *DB) CurrentAnnouncements(ctx context.Context, now time.Time) ([]Announcement, error) {
	return db.announcements(ctx, `WHERE starts_at <= $1 AND (ends_at IS NULL OR ends_at > $1)`, now)
}

// Announcement reads one.
func (db *DB) Announcement(ctx context.Context, id string) (Announcement, error) {
	return scanAnnouncement(db.Pool.QueryRow(ctx, `SELECT `+announcementCols+` FROM announcements WHERE id = $1`, id))
}

// NoticeRecipients counts the users a mail to everybody goes to.
func (db *DB) NoticeRecipients(ctx context.Context) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE disabled_at IS NULL`).Scan(&n)
	return n, err
}

// CreateAnnouncement stores one and, with mail set, queues a mail to every
// user who is not disabled. The mails go out when the announcement starts;
// its text is read then.
func (db *DB) CreateAnnouncement(ctx context.Context, a Announcement, mail bool) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO announcements (`+announcementCols+`) VALUES ($1, $2, $3, $4, $5, $6, $6)`,
			a.ID, a.Title, a.Body, a.StartsAt, a.EndsAt, a.CreatedAt); err != nil {
			return err
		}
		if !mail {
			return nil
		}
		at := a.CreatedAt
		if a.StartsAt.After(at) {
			at = a.StartsAt
		}
		_, err := tx.Exec(ctx, `INSERT INTO mail_outbox (user_id, kind, data, next_at, created_at)
			SELECT id, $1, jsonb_build_object('announcement', $2::text), $3, $3 FROM users WHERE disabled_at IS NULL ORDER BY id`, NoticeAnnouncement, a.ID, at)
		return err
	})
}

// AnnouncementPatch changes an announcement; nil fields stay.
type AnnouncementPatch struct {
	Title, Body *string
	StartsAt    *time.Time
	// EndsAt counts with SetEndsAt: nil removes the end then.
	EndsAt    *time.Time
	SetEndsAt bool
	At        time.Time
	// Check judges the result; an error leaves the row as it was.
	Check func(Announcement) error
}

// PatchAnnouncement changes one. Mails of it not tried yet move with its
// start.
func (db *DB) PatchAnnouncement(ctx context.Context, id string, p AnnouncementPatch) (Announcement, error) {
	var a Announcement
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		if a, err = scanAnnouncement(tx.QueryRow(ctx, `SELECT `+announcementCols+` FROM announcements WHERE id = $1 FOR UPDATE`, id)); err != nil {
			return err
		}
		if p.Title != nil {
			a.Title = *p.Title
		}
		if p.Body != nil {
			a.Body = *p.Body
		}
		moved := p.StartsAt != nil && !p.StartsAt.Equal(a.StartsAt)
		if p.StartsAt != nil {
			a.StartsAt = *p.StartsAt
		}
		if p.SetEndsAt {
			a.EndsAt = p.EndsAt
		}
		a.UpdatedAt = p.At
		if err := p.Check(a); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE announcements SET title = $2, body = $3, starts_at = $4, ends_at = $5, updated_at = $6 WHERE id = $1`,
			id, a.Title, a.Body, a.StartsAt, a.EndsAt, a.UpdatedAt); err != nil {
			return err
		}
		if !moved {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE mail_outbox SET next_at = greatest($2::timestamptz, $3), created_at = greatest($2::timestamptz, $3)
			WHERE kind = $4 AND data->>'announcement' = $1 AND attempts = 0`, id, a.StartsAt, p.At, NoticeAnnouncement)
		return err
	})
	return a, err
}

// DeleteAnnouncement removes one with its mails that are still waiting.
func (db *DB) DeleteAnnouncement(ctx context.Context, id string) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM announcements WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `DELETE FROM mail_outbox WHERE kind = $2 AND data->>'announcement' = $1`, id, NoticeAnnouncement)
		return err
	})
}
