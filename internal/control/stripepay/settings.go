package stripepay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stripe/stripe-go/v87"

	"claudam/internal/agent/vault"
	"claudam/internal/control/commerce"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

const (
	Test = "test"
	Live = "live"

	table   = "stripe_keys"
	apiKey  = "api"
	hook    = "hook"
	oldHook = "old_hook"

	// overlap is how long the signing secret before the last one is still
	// good, for notifications already on their way.
	overlap = 24 * time.Hour
	// callTime bounds one request to Stripe; the SDK tries twice.
	callTime = 10 * time.Second
	// turnTime bounds all requests about one order or one key.
	turnTime = 30 * time.Second
)

var (
	keyRe  = regexp.MustCompile(`^(sk|rk)_(test|live)_[A-Za-z0-9]{8,250}$`)
	hookRe = regexp.MustCompile(`^whsec_[A-Za-z0-9+/=_-]{8,250}$`)
)

// Settings keeps the keys of the two environments (05 §2.7 stripe_keys) and
// is where the orders find their provider.
type Settings struct {
	DB    *pg.DB
	Vault *vault.Vault
	// Origin is the portal's address and WebhookURL where it takes the
	// notifications; both are empty while it is off.
	Origin, WebhookURL string
	Now                func() time.Time
	// API is where Stripe is (tests; empty: Stripe).
	API string

	once     sync.Once
	backends *stripe.Backends
}

func (s *Settings) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// client: the SDK's own log is off, as it writes down what Stripe answers.
func (s *Settings) client(key string) *stripe.Client {
	s.once.Do(func() {
		c := &stripe.BackendConfig{
			HTTPClient: &http.Client{Timeout: callTime, Transport: http.DefaultTransport.(*http.Transport).Clone(),
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
			LeveledLogger:     &stripe.LeveledLogger{Level: stripe.LevelNull},
			MaxNetworkRetries: stripe.Int64(1),
			EnableTelemetry:   stripe.Bool(false),
		}
		if s.API != "" {
			c.URL = &s.API
		}
		s.backends = stripe.NewBackendsWithConfig(c)
	})
	return stripe.NewClient(key, stripe.WithBackends(s.backends))
}

// keys are one environment's, opened.
type keys struct {
	api, hook, oldHook string
	oldUntil           *time.Time
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// stored reads one environment's keys; nil when there are none.
func (s *Settings) stored(ctx context.Context, q querier, mode string) (*keys, error) {
	var k keys
	var ct, nonce [3][]byte
	var keyID string
	err := q.QueryRow(ctx, `SELECT api_ct,api_nonce,hook_ct,hook_nonce,old_hook_ct,old_hook_nonce,old_hook_until,key_id FROM stripe_keys WHERE mode=$1`, mode).
		Scan(&ct[0], &nonce[0], &ct[1], &nonce[1], &ct[2], &nonce[2], &k.oldUntil, &keyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for i, f := range []struct {
		name string
		to   *string
	}{{apiKey, &k.api}, {hook, &k.hook}, {oldHook, &k.oldHook}} {
		if ct[i] == nil {
			continue
		}
		b, err := secrets.OpenField(s.Vault, table, mode, f.name, ct[i], nonce[i], keyID)
		if err != nil {
			return nil, fmt.Errorf("opening the stored Stripe keys (%s): %w", mode, err)
		}
		*f.to = string(b)
	}
	if k.oldUntil != nil && !s.now().Before(*k.oldUntil) {
		k.oldHook, k.oldUntil = "", nil
	}
	return &k, nil
}

func (s *Settings) provider(mode string, k *keys) *provider {
	p := &provider{api: s.client(k.api), live: mode == Live, origin: s.Origin, now: s.now}
	for _, h := range []string{k.hook, k.oldHook} {
		if h != "" {
			p.hooks = append(p.hooks, h)
		}
	}
	return p
}

func (s *Settings) load(ctx context.Context, mode string) (commerce.Provider, error) {
	k, err := s.stored(ctx, s.DB.Pool, mode)
	if err != nil || k == nil {
		return nil, err
	}
	return s.provider(mode, k), nil
}

// All and Chosen make Settings the commerce.Source.
func (s *Settings) All(ctx context.Context) ([]commerce.Provider, error) {
	var out []commerce.Provider
	for _, mode := range []string{Test, Live} {
		p, err := s.load(ctx, mode)
		if err != nil {
			return nil, err
		}
		if p != nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Settings) Chosen(ctx context.Context, name string) (commerce.Provider, error) {
	// Without the portal nobody can come back from a checkout.
	if s.Origin == "" {
		return nil, nil
	}
	if name == "" {
		if err := s.DB.Pool.QueryRow(ctx, `SELECT provider FROM commerce_settings`).Scan(&name); err != nil {
			return nil, err
		}
	}
	switch name {
	case commerce.StripeTest:
		return s.load(ctx, Test)
	case commerce.StripeLive:
		return s.load(ctx, Live)
	}
	return nil, nil
}

// Keys is one environment as shown to the operator, without the keys.
type Keys struct {
	KeySet bool `json:"keySet"`
	// Restricted: the key can do only some things, as it should.
	Restricted bool `json:"restricted"`
	WebhookSet bool `json:"webhookSet"`
	// OldWebhookUntil: the signing secret before this one is good until then.
	OldWebhookUntil *time.Time `json:"oldWebhookUntil,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty"`
}

// View is what the operator sees, and what to register with Stripe.
type View struct {
	Test Keys `json:"test"`
	Live Keys `json:"live"`
	// WebhookURL is nil while the portal has no address.
	WebhookURL *string  `json:"webhookUrl"`
	Events     []string `json:"events"`
	APIVersion string   `json:"apiVersion"`
}

func (s *Settings) View(ctx context.Context) (View, error) {
	v := View{Events: Events, APIVersion: stripe.APIVersion}
	if s.WebhookURL != "" {
		v.WebhookURL = &s.WebhookURL
	}
	rows, err := s.DB.Pool.Query(ctx, `SELECT mode,restricted,hook_ct IS NOT NULL,CASE WHEN old_hook_until>$1 THEN old_hook_until END,updated_at FROM stripe_keys`, s.now())
	if err != nil {
		return v, err
	}
	var mode string
	var k Keys
	_, err = pgx.ForEachRow(rows, []any{&mode, &k.Restricted, &k.WebhookSet, &k.OldWebhookUntil, &k.UpdatedAt}, func() error {
		k.KeySet = true
		if mode == Live {
			v.Live = k
		} else {
			v.Test = k
		}
		k = Keys{}
		return nil
	})
	return v, err
}

// Input is a PUT of one environment's keys. What is absent stays as it is.
type Input struct {
	APIKey        *string `json:"apiKey" claudam:"optional"`
	WebhookSecret *string `json:"webhookSecret" claudam:"optional"`
}

func invalid(field, message string) *resources.Error {
	return resources.Errf(resources.CodeSchemaInvalidValue, "%s", message).WithDetail("field", field)
}

func missingKey() error {
	return resources.Errf(resources.CodeSchemaMissingField, "apiKey: missing field").WithDetail("field", "apiKey")
}

func refused(reason, message string) error {
	return resources.Errf(resources.CodeConflict, "%s", message).WithDetail("reason", reason)
}

func (in Input) check(mode string) error {
	if in.APIKey == nil && in.WebhookSecret == nil {
		return missingKey()
	}
	if in.APIKey != nil {
		m := keyRe.FindStringSubmatch(*in.APIKey)
		if m == nil {
			return invalid("apiKey", "apiKey must be a secret or restricted key of one Stripe account")
		}
		if m[2] != mode {
			return invalid("apiKey", "apiKey belongs to the other environment")
		}
	}
	if in.WebhookSecret != nil && !hookRe.MatchString(*in.WebhookSecret) {
		return invalid("webhookSecret", "webhookSecret must be the signing secret of the event destination")
	}
	return nil
}

// undone are the orders that still need their provider.
const undone = `FROM orders o JOIN payments p ON p.order_id=o.id WHERE p.provider=$1
 AND (o.state IN ('PendingPayment','Processing') OR o.state='Paid' AND NOT EXISTS(SELECT 1 FROM term_grants g WHERE g.order_id=o.id))`

// probe asks Stripe with a new key for everything the key is needed for.
func (s *Settings) probe(ctx context.Context, mode, key string) error {
	ctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	p := s.provider(mode, &keys{api: key})
	one := stripe.ListParams{Limit: stripe.Int64(1), Single: true}
	explain := func(permission string, err error) error {
		if err == nil {
			return nil
		}
		switch f := faultOf(err); f.Class {
		case commerce.FaultKey:
			return invalid("apiKey", "Stripe does not accept this key").WithDetail("reason", f.Class)
		case commerce.FaultPermission:
			return invalid("apiKey", "this key lacks a permission").WithDetail("reason", f.Class).WithDetail("permission", permission)
		case commerce.FaultNoSession:
			return nil
		default:
			return resources.Errf(resources.CodeUnavailable, "Stripe could not be asked about this key").WithDetail("reason", f.Class)
		}
	}
	sessions := p.api.V1CheckoutSessions.List(ctx, &stripe.CheckoutSessionListParams{ListParams: one})
	// There is no such checkout. A key that may not write is told so first.
	_, writeErr := p.api.V1CheckoutSessions.Expire(ctx, "cs_"+mode+"_none", nil)
	intents := p.api.V1PaymentIntents.List(ctx, &stripe.PaymentIntentListParams{ListParams: one})
	disputes := p.api.V1Disputes.List(ctx, &stripe.DisputeListParams{ListParams: one})
	for _, x := range []struct {
		permission string
		err        error
	}{{"Checkout Sessions: Write", sessions.Err()}, {"Checkout Sessions: Write", writeErr}, {"PaymentIntents: Read", intents.Err()}, {"Disputes: Read", disputes.Err()}} {
		if err := explain(x.permission, x.err); err != nil {
			return err
		}
	}
	// Orders under way were made with the account they have to be looked
	// up in. After a day nobody can pay for them, and an account that is
	// gone for good must not stand in the way: they become UnknownSession.
	var session string
	err := s.DB.Pool.QueryRow(ctx, `SELECT p.session_id `+undone+` AND p.session_id IS NOT NULL AND o.created_at>$2 ORDER BY o.created_at DESC LIMIT 1`, p.Mode(), s.now().Add(-24*time.Hour)).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = p.api.V1CheckoutSessions.Retrieve(ctx, session, nil)
	if err != nil && faultOf(err).Class == commerce.FaultNoSession {
		return refused("OtherAccount", "the key does not know the orders under way: it is another account's")
	}
	return explain("Checkout Sessions: Write", err)
}

// Save stores the keys of one environment. A new API key is tried first.
func (s *Settings) Save(ctx context.Context, mode string, in Input) error {
	if err := in.check(mode); err != nil {
		return err
	}
	if in.APIKey != nil {
		if err := s.probe(ctx, mode, *in.APIKey); err != nil {
			return err
		}
	}
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM commerce_settings FOR UPDATE`); err != nil {
			return err
		}
		k, err := s.stored(ctx, tx, mode)
		if err != nil && (in.APIKey == nil || in.WebhookSecret == nil) {
			return err
		}
		if k == nil {
			k = &keys{}
		}
		if in.APIKey == nil && k.api == "" {
			return missingKey()
		}
		if in.APIKey != nil {
			k.api = *in.APIKey
		}
		now := s.now()
		if in.WebhookSecret != nil && *in.WebhookSecret != k.hook {
			if k.hook != "" {
				until := now.Add(overlap)
				k.oldHook, k.oldUntil = k.hook, &until
			}
			k.hook = *in.WebhookSecret
		}
		// All of a row is sealed again together, under one key.
		var ct, nonce [3][]byte
		var keyID string
		for i, f := range []struct{ name, value string }{{apiKey, k.api}, {hook, k.hook}, {oldHook, k.oldHook}} {
			if f.value == "" {
				continue
			}
			if ct[i], nonce[i], keyID, err = secrets.SealField(s.Vault, table, mode, f.name, []byte(f.value)); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO stripe_keys(mode,api_ct,api_nonce,restricted,hook_ct,hook_nonce,old_hook_ct,old_hook_nonce,old_hook_until,key_id,updated_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT(mode) DO UPDATE SET api_ct=excluded.api_ct,api_nonce=excluded.api_nonce,restricted=excluded.restricted,
 hook_ct=excluded.hook_ct,hook_nonce=excluded.hook_nonce,old_hook_ct=excluded.old_hook_ct,old_hook_nonce=excluded.old_hook_nonce,old_hook_until=excluded.old_hook_until,
 key_id=excluded.key_id,updated_at=excluded.updated_at`, mode, ct[0], nonce[0], k.api[0] == 'r', ct[1], nonce[1], ct[2], nonce[2], k.oldUntil, keyID, now)
		return err
	})
}

// Delete forgets the keys of one environment; it reports whether there were
// any. Not while payments go there or orders wait for an answer from it.
func (s *Settings) Delete(ctx context.Context, mode string) (bool, error) {
	found := false
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		var using, waiting bool
		name := modeName(mode == Live)
		if err := tx.QueryRow(ctx, `SELECT payments AND provider=$1 FROM commerce_settings FOR UPDATE`, name).Scan(&using); err != nil {
			return err
		}
		if using {
			return refused("ProviderInUse", "payments are collected with these keys")
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 `+undone+`)`, name).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return refused("OrdersOpen", "orders still have to be looked up with these keys")
		}
		tag, err := tx.Exec(ctx, `DELETE FROM stripe_keys WHERE mode=$1`, mode)
		found = tag.RowsAffected() > 0
		return err
	})
	return found, err
}
