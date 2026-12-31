package pg

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
)

// Retention is how long a suspended tenant waits for a renewal.
const Retention = 7 * 24 * time.Hour

// PaymentKept: no refund or dispute stands against the payment. A refund
// that failed and a dispute that was won leave it valid.
func PaymentKept(adjustment string) bool {
	return adjustment == "" || adjustment == "RefundFailed" || adjustment == "DisputeWon"
}

// AdjustmentPending: the provider has yet to decide.
func AdjustmentPending(adjustment string) bool {
	return adjustment == "Disputed" || adjustment == "RefundPending"
}

const keptAdjustments = `('RefundFailed','DisputeWon')`

type ProductInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Months      int    `json:"months"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	Published   bool   `json:"published"`
	AllowNew    bool   `json:"allowNew"`
	AllowRenew  bool   `json:"allowRenew"`
	Position    int    `json:"position"`
}
type Product struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	ProductInput
}

const productCols = `id,version,name,description,months,amount,currency,published,allow_new,allow_renew,position`

func ScanProduct(row pgx.Row) (p Product, err error) {
	err = notFound(row.Scan(&p.ID, &p.Version, &p.Name, &p.Description, &p.Months, &p.Amount, &p.Currency, &p.Published, &p.AllowNew, &p.AllowRenew, &p.Position))
	return
}
func (db *DB) Products(ctx context.Context, public bool) ([]Product, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+productCols+` FROM products WHERE NOT $1 OR published ORDER BY position,id`, public)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Product, error) { return ScanProduct(row) })
}
func ForSale(ctx context.Context, tx pgx.Tx, id string) (Product, error) {
	return ScanProduct(tx.QueryRow(ctx, `SELECT `+productCols+` FROM products WHERE id=$1 AND published FOR SHARE`, id))
}
func (db *DB) SaveProduct(ctx context.Context, id string, v int, p ProductInput) (Product, error) {
	sql := `INSERT INTO products(id,version,name,description,months,amount,currency,published,allow_new,allow_renew,position)
 VALUES ($1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING ` + productCols
	args := []any{id, p.Name, p.Description, p.Months, p.Amount, p.Currency, p.Published, p.AllowNew, p.AllowRenew, p.Position}
	if v > 0 {
		sql = `UPDATE products SET version=version+1,name=$2,description=$3,months=$4,amount=$5,currency=$6,published=$7,allow_new=$8,allow_renew=$9,position=$10,updated_at=now()
 WHERE id=$1 AND version=$11 RETURNING ` + productCols
		args = append(args, v)
	}
	var saved Product
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		// Match Buy's lock order. Record the moment the last renewal
		// option disappears, even if it comes back before the next scan.
		if _, err := tx.Exec(ctx, `SELECT singleton FROM commerce_settings FOR UPDATE`); err != nil {
			return err
		}
		var err error
		saved, err = ScanProduct(tx.QueryRow(ctx, sql, args...))
		if err != nil {
			return err
		}
		if !saved.Published || !saved.AllowRenew {
			_, err = tx.Exec(ctx, `UPDATE commerce_settings SET outage_since=now()
 WHERE outage_since IS NULL AND NOT EXISTS(SELECT 1 FROM products WHERE published AND allow_renew)`)
		}
		return err
	})
	return saved, err
}

type Buy struct {
	ProductID      string `json:"productId"`
	ProductVersion int    `json:"productVersion"`
	Kind           string `json:"kind"`
	EnvironmentID  string `json:"environmentId,omitempty" claudam:"optional"`
}
type Buyer struct {
	User, Session, Key, Terms string
	Audit                     Audit
}
type Order struct {
	ID            string     `json:"id"`
	Kind          string     `json:"kind"`
	Product       Product    `json:"product"`
	State         string     `json:"state"`
	Progress      string     `json:"progress"`
	EnvironmentID string     `json:"environmentId,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	PaidAt        *time.Time `json:"paidAt,omitempty"`
	StartsAt      *time.Time `json:"startsAt,omitempty"`
	EndsAt        *time.Time `json:"endsAt,omitempty"`
	Adjustment    string     `json:"adjustment,omitempty"`
}
type OrderRecord struct {
	Order
	UserID    string `json:"userId"`
	Email     string `json:"email"`
	SessionID string `json:"sessionId"`
	IntentID  string `json:"intentId"`
	Held      bool   `json:"held"`
	Issue     string `json:"issue"`
	// Reason is why the last check or delivery did not succeed.
	Reason    string     `json:"reason,omitempty"`
	Provider  string     `json:"provider"`
	Cancelled bool       `json:"cancelled"`
	Version   int64      `json:"-"`
	Attempts  int        `json:"attempts"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// Selling is what a visitor can buy now. Test: with cards that are not
// real.
type Selling struct{ Sales, Payments, Test bool }

type Checkout struct {
	Order Order  `json:"order"`
	URL   string `json:"url,omitempty"`
}
type OrderQuery struct {
	ID, User, Before, State, Tenant, Progress string
	From, To                                  *time.Time
	Limit                                     int
}

const progressSQL = `CASE WHEN g.order_id IS NOT NULL THEN 'Delivered' WHEN o.state='Closed' THEN 'Closed'
 WHEN o.held OR o.issue<>'' THEN 'Attention' WHEN o.state<>'Paid' THEN 'Waiting'
 WHEN o.kind='Renew' THEN 'Restoring' WHEN t.phase='Unschedulable' THEN 'Queued'
 WHEN t.phase IN ('Failed','Blocked','Degraded') THEN 'Attention' ELSE 'Preparing' END`

// issueSQL is why an order needs the operator. A payment event deletes
// nothing, so a tenant that was made but never delivered outlives its
// closed order until the operator destroys it.
const issueSQL = `CASE WHEN o.state='Closed' AND NOT o.held AND o.kind='New' AND g.order_id IS NULL AND t.purged_at IS NULL
 AND t.phase NOT IN ('PendingDeletion','Deleting','Deleted','Purged') THEN 'DestroyPending' ELSE o.issue END`

// OrderAttentionSQL selects the orders the operator has to look at, with o
// the order, g its grant and t its tenant. A finished refund is not one.
const OrderAttentionSQL = `(o.held OR (` + issueSQL + `) NOT IN ('','Refunded'))`

const orderSQL = `SELECT o.id,o.kind,o.snapshot,o.state,COALESCE(o.tenant_id,''),o.created_at,o.expires_at,o.paid_at,
 g.starts_at,g.ends_at,COALESCE(o.user_id,''),COALESCE(u.email,''),COALESCE(p.session_id,''),COALESCE(p.intent_id,''),
 o.held,` + issueSQL + `,CASE WHEN o.issue IN ('CheckPending','DeliveryPending') THEN o.reason ELSE '' END,p.provider,o.cancelled,COALESCE(o.owner_version,0),
 COALESCE((SELECT state FROM payment_adjustments a WHERE a.order_id=o.id ORDER BY a.state IN ('Disputed','RefundPending') DESC,a.state IN ` + keptAdjustments + `,updated_at DESC LIMIT 1),''),
 ` + progressSQL + `,o.attempts,p.checked_at,COALESCE(t.ownership_state='Assigned' AND t.owner_user_id=o.user_id AND t.owner_version=o.owner_version AND t.phase NOT IN ('Deleted','Purged'),false)
 FROM orders o JOIN payments p ON p.order_id=o.id
 LEFT JOIN users u ON u.id=o.user_id LEFT JOIN term_grants g ON g.order_id=o.id LEFT JOIN tenants t ON t.id=o.tenant_id `

func readOrder(r pgx.Row, public bool) (o OrderRecord, err error) {
	var owned bool
	err = notFound(r.Scan(&o.ID, &o.Kind, &o.Product, &o.State, &o.EnvironmentID, &o.CreatedAt, &o.ExpiresAt, &o.PaidAt,
		&o.StartsAt, &o.EndsAt, &o.UserID, &o.Email, &o.SessionID, &o.IntentID, &o.Held, &o.Issue, &o.Reason, &o.Provider, &o.Cancelled, &o.Version, &o.Adjustment, &o.Progress, &o.Attempts, &o.CheckedAt, &owned))
	if public && !owned {
		o.EnvironmentID = ""
	}
	return
}

// LockOrder locks an order and then reads it. In one statement, a wait for
// the lock would end with what was there before it, without the delivery
// that held the lock (DeliveryBlocked).
func LockOrder(ctx context.Context, tx pgx.Tx, id string) (OrderRecord, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM orders WHERE id=$1 FOR UPDATE`, id); err != nil {
		return OrderRecord{}, err
	}
	return readOrder(tx.QueryRow(ctx, orderSQL+` WHERE o.id=$1`, id), false)
}
func (db *DB) Order(ctx context.Context, id, user string) (OrderRecord, error) {
	return readOrder(db.Pool.QueryRow(ctx, orderSQL+` WHERE o.id=$1 AND ($2='' OR o.user_id=$2)`, id, user), user != "")
}
func (db *DB) Orders(ctx context.Context, q OrderQuery) ([]OrderRecord, error) {
	rows, err := db.Pool.Query(ctx, orderSQL+` WHERE ($1='' OR o.user_id=$1) AND ($2='' OR o.id=$2)
 AND ($3='' OR o.state=$3 OR ($3='Attention' AND `+OrderAttentionSQL+`)) AND ($4='' OR o.tenant_id=$4)
 AND ($5='' OR (o.created_at,o.id)<(SELECT created_at,id FROM orders WHERE id=$5 AND ($1='' OR user_id=$1)))
 AND ($7='' OR (`+progressSQL+`)=$7)
 AND ($8::timestamptz IS NULL OR o.created_at>=$8) AND ($9::timestamptz IS NULL OR o.created_at<$9)
 ORDER BY o.created_at DESC,o.id DESC LIMIT $6`, q.User, q.ID, q.State, q.Tenant, q.Before, q.Limit, q.Progress, q.From, q.To)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrderRecord, error) { return readOrder(row, q.User != "") })
}

type Term struct {
	State         string     `json:"state"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	RetainUntil   *time.Time `json:"retainUntil,omitempty"`
	LastRenewedAt *time.Time `json:"lastRenewedAt,omitempty"`
	RenewalID     string     `json:"renewalId,omitempty"`
	CanRenew      bool       `json:"canRenew"`
	Anchor        *time.Time `json:"anchor,omitempty"`
	Months        int        `json:"months,omitempty"`
	StopConfirmed bool       `json:"stopConfirmed,omitempty"`
	// CountdownPaused: the operator stopped the work VM before the term ran
	// out. The user cannot renew then, so the data is kept until the stop
	// is lifted, whatever RetainUntil says.
	CountdownPaused bool `json:"countdownPaused,omitempty"`
	// PurchaseClosed: the order was refunded or settled, nothing will be
	// delivered for it.
	PurchaseClosed bool `json:"-"`
}
type rowQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func ReadTerm(ctx context.Context, q rowQuery, id string, now time.Time) (*Term, error) {
	var t Term
	var blocked bool
	err := q.QueryRow(ctx, `SELECT d.state,d.expires_at,d.retain_until,coalesce(d.renewal_id,''),d.anchor,d.months,
 coalesce(d.state='Suspended' AND d.previous_power='Stopped',false),
 EXISTS(SELECT 1 FROM orders o WHERE o.id=d.purchase_id AND o.state='Closed'),
 (SELECT max(g.created_at) FROM term_grants g WHERE g.tenant_id=d.tenant_id AND g.order_id<>d.purchase_id),
 coalesce((CASE WHEN d.state='Active' THEN r.spec->'work'->>'power' ELSE d.previous_power END)='Stopped',true),
 coalesce(d.state IN ('Suspended','Ending') AND r.generation=s.observed_generation AND s.status->'work'->>'power'='stopped',false)
 FROM tenant_terms d JOIN tenants t ON t.id=d.tenant_id
 LEFT JOIN resources r ON r.host=t.host AND r.kind='Tenant' AND r.name=t.id AND r.deleted_at IS NULL
 LEFT JOIN resource_status s ON s.host=t.host AND s.kind='Tenant' AND s.name=t.id WHERE d.tenant_id=$1`, id).Scan(&t.State, &t.ExpiresAt, &t.RetainUntil, &t.RenewalID, &t.Anchor, &t.Months, &t.CountdownPaused, &t.PurchaseClosed, &t.LastRenewedAt, &blocked, &t.StopConfirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t.State == "Active" && !now.Before(*t.ExpiresAt) {
		t.State = "Suspended"
	}
	t.CanRenew = !blocked && (t.State == "Active" || t.State == "Suspended") && now.Before(*t.RetainUntil) && t.RenewalID == ""
	return &t, nil
}
func (t *Term) Paused() bool { return t != nil && t.State != "Active" && t.State != "PendingDelivery" }

// AddMonths always uses the original UTC anchor, even after a short month.
func AddMonths(anchor time.Time, n int) time.Time {
	a := anchor.UTC()
	m := a.Month() + time.Month(n)
	last := time.Date(a.Year(), m+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(a.Year(), m, min(last, a.Day()), a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), time.UTC)
}

// DeliveryBlocked is checked under the tenant lock on placement retries
// and at first Ready. A restored queue must not provision or grant service
// until reconciliation. Legacy tenants have no corresponding term. The
// order stays locked, so that no refund closes it before the delivery the
// caller goes on to write.
func DeliveryBlocked(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, `SELECT c.recovery OR o.held OR o.state<>'Paid' OR EXISTS(SELECT 1 FROM instance WHERE read_only_reason IS NOT NULL)
 FROM tenant_terms d JOIN orders o ON o.id=d.purchase_id CROSS JOIN commerce_settings c
 WHERE d.tenant_id=$1 AND d.state='PendingDelivery' FOR SHARE OF o`, id).Scan(&blocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return blocked, err
}

// Grant is called under the tenant lock at the first delivery, on a
// continuous extension or on confirmed restoration of power.
func Grant(ctx context.Context, tx pgx.Tx, id string, now time.Time, renew bool) error {
	var order, user string
	var current *time.Time
	var months int
	var anchor time.Time
	var total int
	var state string
	err := tx.QueryRow(ctx, `SELECT o.id,o.user_id,(o.snapshot->>'months')::int,t.expires_at,COALESCE(t.anchor,$2),t.months,t.state
 FROM tenant_terms t JOIN orders o ON o.id=CASE WHEN $3 THEN t.renewal_id ELSE t.purchase_id END
 JOIN tenants e ON e.id=t.tenant_id AND e.owner_user_id=o.user_id AND e.owner_version=t.owner_version
 WHERE t.tenant_id=$1 AND o.state='Paid' AND (NOT $3 OR NOT o.held) AND ($3 OR t.state='PendingDelivery') FOR UPDATE OF t`, id, now, renew).Scan(&order, &user, &months, &current, &anchor, &total, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	start := now
	if state == "Active" && current != nil && now.Before(*current) {
		start = *current
	} else {
		anchor = now
		total = 0
	}
	end := AddMonths(anchor, total+months)
	_, err = tx.Exec(ctx, `INSERT INTO term_grants(order_id,tenant_id,starts_at,ends_at,previous_end,created_at) VALUES($1,$2,$3,$4,$5,$6)`, order, id, start, end, current, now)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenant_terms SET anchor=$2,months=$3,expires_at=$4,retain_until=$5,version=version+1,state='Active',renewal_id=NULL,automatic=false WHERE tenant_id=$1`, id, anchor, total+months, end, end.Add(Retention))
	if err != nil {
		return err
	}
	if renew {
		return QueueNotice(ctx, tx, user, "Renewed", NoticeData{Environment: id}, now)
	}
	return nil
}

func OrderAudit(ctx context.Context, tx pgx.Tx, id, action string) error {
	summary, _ := json.Marshal(map[string]string{"result": action})
	return AddAuditTx(ctx, tx, Audit{Actor: "system", Method: "POST", TargetKind: "Order", TargetName: id, Path: "/internal/orders/" + id, RequestSummary: summary, ResultStatus: 200})
}

func Reserved(ctx context.Context, tx pgx.Tx, user string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM orders WHERE user_id=$1 AND kind='New' AND state<>'Closed' AND tenant_id IS NULL`, user).Scan(&n)
	return n, err
}

func CheckReservations(ctx context.Context, tx pgx.Tx, id string, limit, extra int) error {
	n, err := Reserved(ctx, tx, id)
	if err != nil || n == 0 {
		return err
	}
	have, err := CountTenants(ctx, tx, id)
	if err != nil {
		return err
	}
	var incoming int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants t WHERE t.next_owner_user_id=$1 AND t.ownership_state='Transferring' AND `+liveTenant, id).Scan(&incoming); err != nil {
		return err
	}
	if have+incoming+n+extra > limit {
		return ErrTenantLimit
	}
	return nil
}

type PurchaseConflict string

func (p PurchaseConflict) Error() string { return string(p) }

var ErrPaymentOff = errors.New("payment unavailable")
var ErrInvalidEvent = errors.New("invalid payment event")

// liveTenant is the condition that a tenants row t still counts: not
// deleted, whatever its handover.
const liveTenant = `t.phase NOT IN ('Deleted', 'Purged') AND t.purged_at IS NULL`

// CountTenants counts the tenants that are the user's; one being handed
// over counts for the user it is taken from (05 §2.8).
func CountTenants(ctx context.Context, tx pgx.Tx, userID string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants t WHERE t.owner_user_id = $1 AND `+liveTenant, userID).Scan(&n)
	return n, err
}

// Actor identifies the portal account without writing an email to the audit log.
func Actor(userID string) string { return "user:" + userID }

var ErrTenantLimit = errors.New("the user has as many tenants as they may")
var ErrAlreadyDecided = errors.New("the order cannot be fulfilled in this state")
