package api

import (
	"bytes"
	"net/http"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Tier is how far a route is opened to session tokens (11 §6, 08 rules
// 1.14 and 8.8). The admin token can call every route.
type Tier int

const (
	// TierRead is a read route: open to every session.
	TierRead Tier = iota
	// TierSession is login, whoami and logout: not tiered, always open.
	TierSession
	// Tier1 to Tier3 open to operate sessions one at a time, after the
	// web admin has the pages for them (11 §6).
	Tier1
	Tier2
	Tier3
	// TierAdminOnly is not in the web admin: admin token only.
	TierAdminOnly
)

func (t Tier) String() string {
	switch t {
	case TierRead:
		return "read"
	case TierSession:
		return "session"
	case Tier1:
		return "1"
	case Tier2:
		return "2"
	case Tier3:
		return "3"
	case TierAdminOnly:
		return "admin-only"
	}
	return "?"
}

// sessionOpenTiers are the tiers open to operate sessions. Each of the
// three opened after its pages passed with the fixtures, with a rebuild of
// the control plane the owner agreed to (11 §6): M9-06 opened tier 1,
// M9-07 tier 2, M9-08 tier 3. Admin-only routes stay closed.
var sessionOpenTiers = map[Tier]bool{TierRead: true, TierSession: true, Tier1: true, Tier2: true, Tier3: true}

// allowRow is one row of the allow-list. ByBody picks the tier of a route
// whose tier depends on what the request changes; Tier is then the
// highest tier it can give and Min the lowest. Reauth marks a route that
// wants a one-time code from the last 5 minutes (03 §4.9 step 4); every
// tier 3 route wants one without being marked, so a route added there
// later does too.
type allowRow struct {
	Tier   Tier
	Min    Tier
	ByBody func(body []byte) Tier
	Reauth bool
}

func fixed(t Tier) allowRow { return allowRow{Tier: t, Min: t} }

// reauth is a fixed row that wants reauthentication.
func reauth(t Tier) allowRow { return allowRow{Tier: t, Min: t, Reauth: true} }

// wantsReauth reports whether a request of this tier on this row needs a
// fresh one-time code (11 §6: the root password, the login private key
// and the whole of tier 3). The middleware skips it while the one-time
// code is off (03 §4.9 step 4).
func (r allowRow) wantsReauth(tier Tier) bool { return r.Reauth || tier == Tier3 }

// byScope is the retry routes of tenants, hosts and access points: scope
// Steps is tier 1, Flapping and DeleteQuota tier 2.
var byScope = allowRow{Tier: Tier2, Min: Tier1, ByBody: retryTier}

// allowList has one row per route (03 §4.9, 11 §6); a route missing from
// it is closed to sessions, and a test fails.
var allowList = map[string]allowRow{
	// Sessions. The read session and the login credential take the admin
	// token only (M12, 03 §4.9).
	"POST /api/v1/session":                         fixed(TierSession),
	"GET /api/v1/session/login-options":            fixed(TierSession),
	"POST /api/v1/session/reauth":                  fixed(TierSession),
	"GET /api/v1/session":                          fixed(TierSession),
	"DELETE /api/v1/session":                       fixed(TierSession),
	"POST /api/v1/session/read":                    fixed(TierAdminOnly),
	"PUT /api/v1/system/admin-credential":          fixed(TierAdminOnly),
	"POST /api/v1/system/admin-credential/confirm": fixed(TierAdminOnly),
	// 2026-12-20 (08 rule 8.11): the state is a read; the authenticator
	// link is a secret like the root password; the switch is tier 3.
	"GET /api/v1/system/admin-credential":         fixed(TierRead),
	"GET /api/v1/system/admin-credential/otpauth": reauth(Tier2),
	"PUT /api/v1/system/admin-credential/otp":     fixed(Tier3),

	// Reads.
	"GET /api/v1/status":                    fixed(TierRead),
	"GET /api/v1/status/brief":              fixed(TierRead),
	"GET /api/v1/meta":                      fixed(TierRead),
	"GET /api/v1/events":                    fixed(TierRead),
	"GET /api/v1/actions/{id}":              fixed(TierRead),
	"GET /api/v1/system/ssh-public-key":     fixed(TierRead),
	"GET /api/v1/system/backup-remote":      fixed(TierRead),
	"GET /api/v1/system/mail":               fixed(TierRead),
	"GET /api/v1/system/registration":       fixed(TierRead),
	"GET /api/v1/system/google-login":       fixed(TierRead),
	"GET /api/v1/products":                  fixed(TierRead),
	"GET /api/v1/orders":                    fixed(TierRead),
	"GET /api/v1/orders/{id}":               fixed(TierRead),
	"GET /api/v1/payments/status":           fixed(TierRead),
	"GET /api/v1/payments/stripe":           fixed(TierRead),
	"PUT /api/v1/payments/stripe/{mode}":    reauth(Tier2),
	"DELETE /api/v1/payments/stripe/{mode}": reauth(Tier2),
	"POST /api/v1/products":                 fixed(Tier1),
	"PATCH /api/v1/products/{id}":           fixed(Tier1),
	"POST /api/v1/orders/{id}/reconcile":    fixed(Tier1),
	"POST /api/v1/orders/{id}/retry":        fixed(Tier1),
	"PUT /api/v1/payments/settings":         fixed(Tier2),
	"POST /api/v1/payments/end-recovery":    fixed(Tier2),
	"POST /api/v1/orders/{id}/hold":         fixed(Tier2),
	"POST /api/v1/orders/{id}/release":      fixed(Tier2),
	"POST /api/v1/orders/{id}/close":        fixed(Tier2),
	"GET /api/v1/users":                     fixed(TierRead),
	"GET /api/v1/users/{id}":                fixed(TierRead),
	"GET /api/v1/announcements":             fixed(TierRead),
	"GET /api/v1/openapi.json":              fixed(TierRead),
	"GET /api/v1/software":                  fixed(TierRead),
	"GET /api/v1/software/{name}":           fixed(TierRead),
	"GET /api/v1/hosts":                     fixed(TierRead),
	"GET /api/v1/hosts/{h}":                 fixed(TierRead),
	"GET /api/v1/hosts/{h}/access-point":    fixed(TierRead),
	"GET /api/v1/tenants":                   fixed(TierRead),
	"GET /api/v1/tenants/{id}":              fixed(TierRead),
	"GET /api/v1/tenants/{id}/history":      fixed(TierRead),
	"GET /api/v1/tenants/{id}/metrics/work": fixed(TierRead),
	"GET /api/v1/proxies":                   fixed(TierRead),
	"GET /api/v1/templates":                 fixed(TierRead),
	"GET /api/v1/artifacts":                 fixed(TierRead),
	"GET /api/v1/audit":                     fixed(TierRead),
	"GET /api/v1/system/backups":            fixed(TierRead),
	"GET /api/v1/actions":                   fixed(TierRead),
	"GET /api/v1/proxies/{id}/history":      fixed(TierRead),
	"GET /api/v1/sessions":                  fixed(TierRead),
	"GET /api/v1/tenants/{id}/credentials":  reauth(Tier2),

	// Tier 1.
	"POST /api/v1/proxies/{id}/test":                             fixed(Tier1),
	"POST /api/v1/proxies/{id}/quality":                          fixed(Tier1),
	"POST /api/v1/tenants":                                       fixed(Tier1),
	"PUT /api/v1/tenants/{id}/access-key":                        fixed(Tier1),
	"POST /api/v1/tenants/{id}/actions/verify":                   fixed(Tier1),
	"POST /api/v1/tenants/{id}/actions/restart-gateway-services": fixed(Tier1),
	"POST /api/v1/tenants/{id}/actions/undelete":                 fixed(Tier1),
	"POST /api/v1/proxies/import":                                fixed(Tier1),
	"PATCH /api/v1/proxies/{id}":                                 fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/resume-proxy-swap":           fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/cordon":                      fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/uncordon":                    fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/pause":                       fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/resume":                      fixed(Tier1),
	"POST /api/v1/hosts/{h}/actions/run-checks":                  fixed(Tier1),
	"POST /api/v1/templates/{name}/actions/retry":                fixed(Tier1),
	"POST /api/v1/system/backup":                                 fixed(Tier1),
	"PUT /api/v1/system/registration":                            fixed(Tier1),
	"PATCH /api/v1/users/{id}":                                   fixed(Tier1),
	"POST /api/v1/announcements":                                 fixed(Tier1),
	"PATCH /api/v1/announcements/{id}":                           fixed(Tier1),
	"DELETE /api/v1/announcements/{id}":                          fixed(Tier1),
	"POST /api/v1/events/ack":                                    fixed(Tier1),
	"DELETE /api/v1/sessions/{id}":                               fixed(Tier1),

	// Tier 1 or 2 by body.
	"PATCH /api/v1/tenants/{id}":                        {Tier: Tier2, Min: Tier1, ByBody: patchTenantTier},
	"POST /api/v1/tenants/{id}/actions/retry":           byScope,
	"POST /api/v1/hosts/{h}/actions/retry":              byScope,
	"POST /api/v1/hosts/{h}/access-point/actions/retry": byScope,

	// Tier 2.
	"DELETE /api/v1/proxies/{id}":                       fixed(Tier2),
	"DELETE /api/v1/tenants/{id}":                       fixed(Tier2),
	"POST /api/v1/tenants/{id}/actions/reset-work":      fixed(Tier2),
	"POST /api/v1/tenants/{id}/actions/rebuild-gateway": fixed(Tier2),
	"DELETE /api/v1/tenants/{id}/access-key":            fixed(Tier2),
	"PUT /api/v1/tenants/{id}/services":                 fixed(Tier2),
	"PUT /api/v1/tenants/{id}/meridian/frozen":          fixed(Tier2),
	// M10-10 login keys (08 rule 5.18): reading the private key, dropping
	// the only copy, replacing the tenant's key are all tier 2.
	"GET /api/v1/tenants/{id}/credentials/access-key":       reauth(Tier2),
	"DELETE /api/v1/tenants/{id}/credentials/access-key":    fixed(Tier2),
	"POST /api/v1/tenants/{id}/actions/generate-access-key": fixed(Tier2),
	// A template decides what every later VM starts from (2026-12-25, 08
	// rule 8.17).
	"POST /api/v1/templates":                              fixed(Tier2),
	"PUT /api/v1/hosts/{h}/default-templates":             fixed(Tier2),
	"DELETE /api/v1/templates/{name}":                     fixed(Tier2),
	"PATCH /api/v1/hosts/{h}/access-point":                fixed(Tier2),
	"POST /api/v1/hosts/{h}/access-point/actions/rebuild": fixed(Tier2),
	"DELETE /api/v1/hosts/{h}/access-point":               fixed(Tier2),
	"POST /api/v1/hosts/{h}/actions/allow-bulk-delete":    fixed(Tier2),
	// The order runs the same scripts and can be put back (08 rule 5.24).
	"PUT /api/v1/software":           fixed(Tier1),
	"PUT /api/v1/software/{name}":    fixed(Tier2),
	"DELETE /api/v1/software/{name}": fixed(Tier2),
	// Backup uploads in the web admin (2026-12-19, 11 §6): the settings
	// carry the bucket's secret, so each wants a fresh code.
	"PUT /api/v1/system/backup-remote":       reauth(Tier2),
	"DELETE /api/v1/system/backup-remote":    reauth(Tier2),
	"POST /api/v1/system/backup-remote/test": reauth(Tier2),
	"DELETE /api/v1/users/{id}":              fixed(Tier2),
	"PUT /api/v1/tenants/{id}/owner":         fixed(Tier2),
	// The user portal (M14, 03 §4.13): both carry a secret.
	"PUT /api/v1/system/mail":            reauth(Tier2),
	"DELETE /api/v1/system/mail":         reauth(Tier2),
	"POST /api/v1/system/mail/test":      reauth(Tier2),
	"PUT /api/v1/system/google-login":    reauth(Tier2),
	"DELETE /api/v1/system/google-login": reauth(Tier2),

	// Tier 3.
	"PATCH /api/v1/hosts/{h}/config":                  fixed(Tier3),
	"POST /api/v1/hosts/{h}/actions/firewall-apply":   fixed(Tier3),
	"POST /api/v1/hosts/{h}/actions/upgrade-packages": fixed(Tier3),
	"POST /api/v1/hosts/{h}/actions/reboot":           fixed(Tier3),
	"PUT /api/v1/hosts/{h}/agent-release":             fixed(Tier3),
	"POST /api/v1/hosts/{h}/actions/reinstall-agent":  fixed(Tier3),
	// M11-06, M11-07 (11 §6).
	"POST /api/v1/hosts/{h}/migrate-layout":  fixed(Tier3),
	"POST /api/v1/hosts/{h}/migrate-objects": fixed(Tier3),

	// Not in the web admin.
	"POST /api/v1/hosts":                                  fixed(TierAdminOnly),
	"POST /api/v1/hosts/{h}/enroll":                       fixed(TierAdminOnly),
	"POST /api/v1/hosts/{h}/actions/probe-trial":          fixed(TierAdminOnly),
	"POST /api/v1/system/takeover":                        fixed(TierAdminOnly),
	"POST /api/v1/hosts/{h}/resources/{kind}/{name}/held": fixed(TierAdminOnly),
}

// patchTenantTier: changing the proxy is tier 2 (the old proxy is never
// used again), anything else tier 1. A body the handler would not accept
// counts as the highest tier.
func patchTenantTier(body []byte) Tier {
	if len(bytes.TrimSpace(body)) == 0 {
		return Tier1
	}
	var req patchTenantReq
	if resources.DecodeStrict(body, &req) != nil {
		return Tier2
	}
	if p := bytes.TrimSpace(req.Proxy); len(p) > 0 && string(p) != "null" {
		return Tier2
	}
	return Tier1
}

// retryTier: scope Steps (also the default of an empty body) is tier 1,
// anything else tier 2.
func retryTier(body []byte) Tier {
	if len(bytes.TrimSpace(body)) == 0 {
		return Tier1
	}
	var p resources.RetryParams
	if resources.DecodeStrict(body, &p) != nil || p.Scope != resources.RetryScopeSteps {
		return Tier2
	}
	return Tier1
}

func sessionRefused(reason, format string, args ...any) error {
	e := Errorf(http.StatusForbidden, resources.CodeForbidden, format, args...)
	e.Err = e.Err.WithDetail("reason", reason)
	return e
}

// allowSession applies the allow-list to a session (03 §4.9 step 3) and
// returns the tier the request falls in. A read session may call reads
// and the session routes only. A route whose tier depends on the body
// reads it only if that could open the route.
func (s *Server) allowSession(sess *pg.Session, row allowRow, listed bool, readBody func() ([]byte, error)) (Tier, error) {
	if !listed {
		return 0, sessionRefused("NotOpenToSessions", "this route is not open to session tokens")
	}
	if sess.Scope == sessionScopeRead && row.Tier != TierRead && row.Tier != TierSession {
		return 0, sessionRefused("ReadScope", "a read session can only read")
	}
	tier := row.Tier
	if row.ByBody != nil {
		if !s.openTiers[row.Min] {
			return 0, sessionRefused("NotOpenToSessions", "this route is not open to session tokens yet")
		}
		body, err := readBody()
		if err != nil {
			return 0, err
		}
		tier = row.ByBody(body)
	}
	if !s.openTiers[tier] {
		return 0, sessionRefused("NotOpenToSessions", "this route is not open to session tokens yet")
	}
	return tier, nil
}
