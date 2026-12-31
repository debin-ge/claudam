package commerce

import (
	"context"
	"errors"
	"fmt"
	"time"

	"claudam/internal/store/pg"
)

// The names of the two Stripe environments. An order keeps the name of the
// provider it was made with, so a test payment never settles a real order.
const (
	StripeTest = "stripe_test"
	StripeLive = "stripe_live"
)

// Event is a notification with a valid signature. It names a checkout or,
// for a dispute, a payment. With neither it is about something else.
type Event struct{ ID, Session, Intent, Kind string }

// Receipt is what the provider says about a checkout. State is Open,
// Processing, Paid or Closed.
type Receipt struct {
	Order, Session, Intent, Mode, Currency, State, URL string
	Amount                                             int64
	Adjustments                                        []Adjustment
}

// Adjustment is a refund or a dispute. State is RefundPending, Refunded,
// RefundFailed, Disputed, DisputeWon or DisputeLost.
type Adjustment struct {
	ID, State string
	Amount    int64
}

// returned: the whole payment went back to the customer.
func (r Receipt) returned() bool {
	for _, a := range r.Adjustments {
		if a.State == "Refunded" && a.Amount == r.Amount {
			return true
		}
	}
	return false
}

// Provider collects the payments. What it cannot do it answers with a Fault.
type Provider interface {
	Mode() string
	// Create opens the order's one checkout, or finds the one opened
	// before. It never opens one after the order ran out.
	Create(context.Context, pg.OrderRecord) (Receipt, error)
	Lookup(context.Context, string) (Receipt, error)
	Expire(context.Context, string) (Receipt, error)
	Verify([]byte, string, time.Time) (Event, error)
}

// Source knows the providers. The operator can set one up, change its keys
// and choose another while the control plane runs.
type Source interface {
	// All returns every provider that is set up.
	All(context.Context) ([]Provider, error)
	// Chosen returns the named provider or, for "", the one new orders go
	// to; nil when it is not set up.
	Chosen(context.Context, string) (Provider, error)
}

// Only is the Source of a single provider that is always there.
type Only struct{ Provider }

func (o Only) All(context.Context) ([]Provider, error)          { return []Provider{o.Provider}, nil }
func (o Only) Chosen(context.Context, string) (Provider, error) { return o.Provider, nil }

// What kept a provider from answering (02 §7.4).
const (
	FaultUnreachable = "Unreachable"
	FaultKey         = "KeyRejected"
	FaultPermission  = "PermissionDenied"
	FaultRate        = "RateLimited"
	FaultProvider    = "ProviderError"
	FaultRefused     = "RequestRefused"
	FaultNoSession   = "SessionNotFound"
	FaultAddress     = "UntrustedAddress"
)

// Fault carries no text of the provider's: that may name a checkout or
// repeat part of a key. The rest goes to the log.
type Fault struct {
	Class string
	// Never: the order has no checkout and will not get one. Class is
	// empty when it only ran out of time.
	Never         bool
	Status        int
	Code, Request string
}

func (f *Fault) Error() string {
	return fmt.Sprintf("payment provider: %s (status %d, code %q, request %q)", f.Class, f.Status, f.Code, f.Request)
}

func faultOf(err error) Fault {
	var f *Fault
	if errors.As(err, &f) {
		return *f
	}
	return Fault{Class: FaultUnreachable}
}

func (s *Service) all(ctx context.Context) ([]Provider, error) {
	if s.Providers == nil {
		return nil, nil
	}
	return s.Providers.All(ctx)
}

// Chosen is Source.Chosen, also without a Source.
func (s *Service) Chosen(ctx context.Context, name string) (Provider, error) {
	if s.Providers == nil {
		return nil, nil
	}
	return s.Providers.Chosen(ctx, name)
}

// named is the provider an order was made with; nil when its keys are gone.
func (s *Service) named(ctx context.Context, mode string) (Provider, error) {
	list, err := s.all(ctx)
	for _, p := range list {
		if p.Mode() == mode {
			return p, nil
		}
	}
	return nil, err
}

// blame notes why the provider did not answer, for the log and for the
// operator's page.
func (s *Service) blame(ctx context.Context, order string, err error) {
	f := faultOf(err)
	if f.Class == "" || ctx.Err() != nil {
		return
	}
	s.log().Warn("payment provider unavailable", "order", order, "class", f.Class, "status", f.Status, "code", f.Code, "request", f.Request)
	if _, err := s.DB.Pool.Exec(ctx, `UPDATE commerce_settings SET failure=$1,failure_code=$2,failed_at=$3`, f.Class, f.Code, s.now()); err != nil {
		s.log().Error("the provider's failure was not recorded", "err", err)
	}
}
