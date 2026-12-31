//go:build mockpayments

package app

import (
	"claudam/internal/control/commerce"
	"claudam/internal/control/mockpay"
	"claudam/internal/control/portal"
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

func init() {
	configureSimulator = func(p *portal.Server, a *App) error {
		if os.Getenv("CLAUDAM_MOCK_PAYMENTS") != "1" {
			return nil
		}
		u, err := url.Parse(p.Origin)
		if err != nil || !(u.Hostname() == "localhost" || strings.HasSuffix(u.Hostname(), ".localhost")) {
			return fmt.Errorf("mock checkout requires localhost")
		}
		m, err := mockpay.New(context.Background(), p.DB, time.Now)
		if err != nil {
			return err
		}
		a.API.Commerce.Providers = commerce.Only{Provider: m}
		p.TestCheckout = m.Checkout(a.API.Commerce)
		return nil
	}
}
