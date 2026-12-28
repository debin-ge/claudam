package deploy

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"claudam/internal/control/portal"
)

// portalMark is in the user portal's page and in no other (its <title>).
const portalMark = "claudam 工作环境"

// portalState is what scriptPortalState printed.
type portalState struct {
	admin, site, origin, contact, pilot string
	pages                               bool // the release has the user portal
}

func (d *Deployer) portalState(ctx context.Context) (portalState, error) {
	out, err := d.run(ctx, script{body: scriptPortalState}, runOpts{capture: true})
	if err != nil {
		return portalState{}, fmt.Errorf("reading the host: %w", err)
	}
	var s portalState
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "admin":
			s.admin = v
		case "site":
			s.site = v
		case "origin":
			s.origin = v
		case "contact":
			s.contact = v
		case "pilot":
			s.pilot = v
		case "pages":
			s.pages = v == "yes"
		}
	}
	return s, nil
}

func (s portalState) open() bool { return s.site == "portal" }

// registration is GET /api/v1/system/registration (03 §4.13).
type registration struct {
	Open         bool `json:"open"`
	PilotEnabled bool `json:"pilotEnabled"`
}

func (r registration) String() string {
	switch {
	case r.PilotEnabled:
		return "only the addresses of the restricted trial"
	case r.Open:
		return "open to everybody"
	}
	return "closed"
}

func (a *apiClient) registration(ctx context.Context) (r registration, err error) {
	if err = a.do(ctx, "GET", "/api/v1/system/registration", nil, &r); err != nil {
		err = fmt.Errorf("reading whether registration is open: %w", err)
	}
	return r, err
}

var errNotInstalled = errors.New("nothing is installed on the host (/opt/claudam/current)")

// PortalOn opens the user portal on the main domain (09 §16.3 step 2), or
// changes the address its pages show. When it does not come up, the main
// domain goes back to "not open", unless it was open before this run. A
// closed portal is not opened while registration is open to everybody.
func (d *Deployer) PortalOn(ctx context.Context) error {
	version := d.currentVersion()
	if version == "" {
		return errNotInstalled
	}
	if d.Cfg.UserContact == "" {
		return errors.New("deploy.env has no USER_CONTACT, the mail address the user portal shows (09 §13, §16.3)")
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	const total = 4
	d.section(fmt.Sprintf("[1/%d] the main domain now", total))
	before, err := d.portalState(ctx)
	if err != nil {
		return err
	}
	d.printf("  = %s\n", orNone(before.site))
	if !before.open() {
		// The switch can be on while the portal is closed. Opening it then
		// would let everybody in before the restricted trial.
		reg, err := api.registration(ctx)
		if err != nil {
			return err
		}
		if reg.Open {
			return errors.New("registration is open to everybody: pause it in the web admin first; nothing was changed (09 §16.3)")
		}
		d.printf("  = registration: %s\n", reg)
	}

	since := time.Now()
	err = func() error {
		if _, err := d.step(ctx, 2, total, "control.env, restart: the user portal on "+d.Cfg.Domain,
			script{vars: [][2]string{{"domain", d.Cfg.Domain}, {"contact", d.Cfg.UserContact}}, body: scriptPortalOn}, runOpts{}); err != nil {
			return err
		}
		d.section(fmt.Sprintf("[3/%d] both services run", total))
		if _, err := d.waitVersion(ctx, api, version, since); err != nil {
			return err
		}
		_, err := d.step(ctx, 4, total, "the user portal on "+d.Cfg.Domain+" (up to 3 minutes)",
			script{vars: [][2]string{{"domain", d.Cfg.Domain}, {"mark", portalMark}}, body: scriptPortalUp}, runOpts{})
		return err
	}()
	var ee *ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee) && ee.Code == exitRefused:
		return err // nothing was changed
	case ctx.Err() != nil:
		return fmt.Errorf("%w; run portal-on again, or portal-off to close it", err)
	case before.open():
		return fmt.Errorf("%w; it was open before this run and stays so: claudam-deploy portal-off closes it (09 §16.5)", err)
	default:
		d.section("the user portal does not come up: back to \"not open\"")
		if err2 := d.closePortal(ctx, api, version); err2 != nil {
			return fmt.Errorf("%v; and closing it again failed too: %w", err, err2)
		}
		return fmt.Errorf("not opened: %w; %s says \"not open\" again", err, d.Cfg.Domain)
	}
	reg, err := api.registration(ctx)
	if err != nil {
		return err
	}
	d.printf("\nthe user portal is at https://%s; registration: %s\n", d.Cfg.Domain, reg)
	d.printf("next: SMTP and Google in the web admin, then the restricted trial (09 §16.3)\n")
	return nil
}

func (d *Deployer) closePortal(ctx context.Context, api *apiClient, version string) error {
	since := time.Now()
	if _, err := d.run(ctx, script{vars: [][2]string{{"domain", d.Cfg.Domain}}, body: scriptPortalOff}, runOpts{}); err != nil {
		return err
	}
	_, err := d.waitVersion(ctx, api, version, since)
	return err
}

// PortalOff closes the user portal (09 §16.5). It also works while the
// services are stopped, and then leaves them so.
func (d *Deployer) PortalOff(ctx context.Context) error {
	if d.currentVersion() == "" {
		return errNotInstalled
	}
	if _, err := d.step(ctx, 1, 1, "remove the user portal from control.env, restart",
		script{vars: [][2]string{{"domain", d.Cfg.Domain}}, body: scriptPortalOff}, runOpts{}); err != nil {
		return err
	}
	d.printf("\nthe user portal is closed; accounts and environments stay as they are (09 §16.5)\n")
	return nil
}

// PortalPilotOn installs the list of the restricted trial (09 §16.3 step
// 4). file is what the owner wrote: checked here by the rule claudam-control
// has for it, sent on standard input, and never printed.
func (d *Deployer) PortalPilotOn(ctx context.Context, file []byte) error {
	version := d.currentVersion()
	if version == "" {
		return errNotInstalled
	}
	emails, err := portal.ParsePilotEmails(file)
	if err != nil {
		return fmt.Errorf("the list of addresses: %w (09 §16.3)", err)
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	const total = 3
	d.section(fmt.Sprintf("[1/%d] registration is closed", total))
	// The list does not change the switch in the database: left open, it
	// would let everybody in again once the trial is over.
	reg, err := api.registration(ctx)
	if err != nil {
		return err
	}
	if reg.Open {
		return errors.New("registration is open to everybody: pause it in the web admin first; nothing was changed (09 §16.3)")
	}
	d.printf("  = %s\n", reg)
	since := time.Now()
	if _, err := d.step(ctx, 2, total, "the list of the restricted trial, restart",
		script{vars: [][2]string{{"domain", d.Cfg.Domain}, {"count", strconv.Itoa(len(emails))}}, body: scriptPilotOn},
		runOpts{stdin: strings.NewReader(strings.Join(emails, "\n") + "\n"), stdinNote: fmt.Sprintf("the list, %d addresses", len(emails))}); err != nil {
		return err
	}
	d.section(fmt.Sprintf("[3/%d] claudam-control takes the list", total))
	if _, err := d.waitVersion(ctx, api, version, since); err != nil {
		return err
	}
	if reg, err = api.registration(ctx); err != nil {
		return err
	}
	if !reg.PilotEnabled {
		return errors.New("claudam-control does not take the list (journalctl -u claudam-control on the host); nobody can register")
	}
	d.printf("\nregistration: %s (%d)\n", reg, len(emails))
	return nil
}

// PortalPilotOff ends the restricted trial (09 §16.3 step 7).
func (d *Deployer) PortalPilotOff(ctx context.Context) error {
	version := d.currentVersion()
	if version == "" {
		return errNotInstalled
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	api := d.api(token)
	const total = 2
	since := time.Now()
	if _, err := d.step(ctx, 1, total, "remove the list of the restricted trial, restart",
		script{vars: [][2]string{{"domain", d.Cfg.Domain}}, body: scriptPilotOff}, runOpts{}); err != nil {
		return err
	}
	d.section(fmt.Sprintf("[2/%d] registration is closed", total))
	if _, err := d.waitVersion(ctx, api, version, since); err != nil {
		return err
	}
	reg, err := api.registration(ctx)
	if err != nil {
		return err
	}
	if reg.Open {
		return errors.New("the list is gone, and registration is open to everybody: pause it in the web admin unless that is wanted")
	}
	d.printf("\nregistration: %s; accounts that exist still log in\n", reg)
	return nil
}

// ParseSMTP checks portal-check's --smtp: a server's name and port.
func ParseSMTP(v string) error {
	host, port, err := net.SplitHostPort(v)
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || n < 1 || n > 65535 || !domainRE.MatchString(strings.ToLower(host)) {
		return fmt.Errorf("--smtp %q must be <server name>:<port>", v)
	}
	return nil
}

// fetched is one answer straight from HOST.
type fetched struct {
	status int
	body   []byte
}

// fetch asks HOST's 443 for a page of name from this computer, as anybody
// outside would, without this computer's resolver.
func (d *Deployer) fetch(ctx context.Context, name, path string) (fetched, error) {
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: d.Roots, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.dial(ctx, net.JoinHostPort(d.Cfg.Host, "443"))
		}}
	hc := &http.Client{Transport: tr, Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+name+path, nil)
	if err != nil {
		return fetched{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fetched{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return fetched{status: resp.StatusCode, body: body}, err
}

// PortalCheck is the read-only check of 09 §16.3 step 1: before the portal
// is open what it needs of others, afterwards also how it looks from
// outside. smtp is "" or a server's name and port.
func (d *Deployer) PortalCheck(ctx context.Context, smtp string) error {
	if d.currentVersion() == "" {
		return errNotInstalled
	}
	if smtp != "" {
		if err := ParseSMTP(smtp); err != nil {
			return err
		}
	}
	d.section("check of the user portal (read-only: nothing changes)")
	var failed []string
	item := func(ok bool, name, detail string) {
		mark := "ok  "
		if !ok {
			mark = "FAIL"
			failed = append(failed, name)
		}
		d.printf("  [%s] %s: %s\n", mark, name, detail)
	}
	st, err := d.portalState(ctx)
	if err != nil {
		return err
	}
	item(st.pages, "the release has the user portal", d.currentVersion())
	item(st.admin != d.Cfg.Domain, "the web admin has a name of its own", orNone(st.admin))

	out, err := d.run(ctx, script{vars: [][2]string{{"smtp", smtp}}, body: scriptPortalReach}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("connecting from the host: %w", err)
	}
	reach := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			reach[k] = v
		}
	}
	reached := func(k, name string) {
		detail, ok := strings.CutPrefix(reach[k], "ok ")
		item(ok, name, orNone(detail))
	}
	reached("google", "the host reaches oauth2.googleapis.com:443")
	if smtp != "" {
		reached("smtp", "the host reaches "+smtp+" with TLS and a certificate it trusts")
	}

	ok, detail, err := d.resolvesHere(ctx, d.Cfg.Domain)
	if err != nil {
		return err
	}
	item(ok, d.Cfg.Domain+" resolves to HOST only", detail)
	if !st.open() {
		d.printf("  [-   ] the user portal is not open yet (claudam-deploy portal-on)\n")
	} else {
		d.checkPortalOutside(ctx, st, item)
	}
	if len(failed) > 0 {
		return fmt.Errorf("portal check failed: %s", strings.Join(failed, "; "))
	}
	d.printf("\nportal check passed\n")
	return nil
}

// checkPortalOutside looks at the open portal from this computer: each of
// the two names has its own pages and its own API, and not the other's.
func (d *Deployer) checkPortalOutside(ctx context.Context, st portalState, item func(ok bool, name, detail string)) {
	main := d.Cfg.Domain
	item(st.origin == "https://"+main && st.contact != "", "settings on the host", fmt.Sprintf("origin %s, contact %s, restricted trial %s",
		orNone(st.origin), orNone(st.contact), map[bool]string{true: "on", false: "off"}[st.pilot != ""]))
	d.printf("  (this computer: connections to HOST's 443)\n")
	ok, detail := d.checkOwnCertificate(ctx, main)
	item(ok, "the certificate of "+main+" is from Let's Encrypt", detail)

	// ask judges one answer; a failed connection fails the item.
	ask := func(what, name, path string, judge func(fetched) (bool, string)) {
		f, err := d.fetch(ctx, name, path)
		if err != nil {
			item(false, what, err.Error())
			return
		}
		ok, detail := judge(f)
		item(ok, what, detail)
	}
	notFound := func(f fetched) (bool, string) {
		return f.status == http.StatusNotFound, strconv.Itoa(f.status)
	}
	ask("https://"+main+"/ is the user portal", main, "/", func(f fetched) (bool, string) {
		return f.status == http.StatusOK && bytes.Contains(f.body, []byte(portalMark)), strconv.Itoa(f.status)
	})
	ask("its API answers", main, "/api/user/v1/options", func(f fetched) (bool, string) {
		var o struct {
			RegistrationOpen, PilotEnabled, EmailEnabled, GoogleEnabled *bool
		}
		if f.status != http.StatusOK || json.Unmarshal(f.body, &o) != nil || o.RegistrationOpen == nil || o.PilotEnabled == nil || o.EmailEnabled == nil || o.GoogleEnabled == nil {
			return false, strconv.Itoa(f.status)
		}
		return true, fmt.Sprintf("registration: %s; mail set up: %t; Google set up: %t",
			registration{Open: *o.RegistrationOpen, PilotEnabled: *o.PilotEnabled}, *o.EmailEnabled, *o.GoogleEnabled)
	})
	ask("the web admin's API is not on "+main, main, "/api/v1/status/brief", notFound)
	ask("the user portal's API is not on "+st.admin, st.admin, "/api/user/v1/options", notFound)
}
