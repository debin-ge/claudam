package deploy

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MoveAdmin gives the web admin the name deploy.env has for it, ADMIN_DOMAIN
// (09 §16.2). It is a command of its own and no part of an upgrade: when no
// certificate comes for the new name, the name goes back, not the release. A
// run that was cut off is finished by the next one; when everything is in
// place nothing changes.
func (d *Deployer) MoveAdmin(ctx context.Context) error {
	version := d.currentVersion()
	if version == "" {
		return errors.New("nothing is installed on the host (/opt/claudam/current)")
	}
	token, err := d.localToken()
	if err != nil {
		return err
	}
	to := d.Cfg.AdminDomain
	const total = 4
	d.section(fmt.Sprintf("[1/%d] %s leads to this host", total, to))
	out, err := d.run(ctx, script{body: scriptAdminState}, runOpts{capture: true})
	if err != nil {
		return fmt.Errorf("reading the host: %w", err)
	}
	from := goBackTo(out, to)
	ok, detail, err := d.resolvesHere(ctx, to)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s must resolve to HOST only, and not through Cloudflare's proxy: %s; nothing was changed (09 §16.1)", to, detail)
	}
	d.printf("  = %s: %s\n", to, detail)

	api := d.api(token)
	since := time.Now()
	steps := func(admin string) error {
		if _, err := d.step(ctx, 2, total, "control.env, restart: the web admin on "+admin, d.moveScript(admin), runOpts{}); err != nil {
			return err
		}
		d.section(fmt.Sprintf("[3/%d] both services run", total))
		if _, err := d.waitVersion(ctx, api, version, since); err != nil {
			return err
		}
		_, err := d.step(ctx, 4, total, "certificate for "+admin+" (up to 3 minutes)", script{vars: [][2]string{{"admin", admin},
			{"domain", d.Cfg.Domain}, {"since", strconv.FormatInt(since.Unix()-1, 10)}}, body: scriptAdminCert}, runOpts{})
		return err
	}
	if err := steps(to); err != nil {
		var ee *ExitError
		switch {
		case errors.As(err, &ee) && ee.Code == exitRefused:
			return err // nothing was changed
		case ctx.Err() != nil:
			return fmt.Errorf("%w; run move-admin again: it goes on from here", err)
		case from == "":
			return err
		}
		d.section("the web admin does not come up on " + to + ": back to " + from)
		since = time.Now()
		if err2 := steps(from); err2 != nil {
			return fmt.Errorf("%v; and going back to %s failed too: %w", err, from, err2)
		}
		if _, err2 := d.run(ctx, script{body: scriptAdminMoved}, runOpts{}); err2 != nil {
			return fmt.Errorf("%v; the web admin is on %s again: %w", err, from, err2)
		}
		return fmt.Errorf("not moved: %w; the web admin is on %s again", err, from)
	}
	if _, err := d.run(ctx, script{body: scriptAdminMoved}, runOpts{}); err != nil {
		return err
	}
	d.printf("\nthe web admin is at https://%s\n", to)
	if to != d.Cfg.Domain {
		d.printf("next: log in there, then change the bookmark, and let the password manager fill the password in on exactly this name (09 §16.2)\n")
	}
	return nil
}

// exitRefused is how the scripts end when they changed nothing.
const exitRefused = 3

func (d *Deployer) moveScript(admin string) script {
	return script{vars: [][2]string{{"domain", d.Cfg.Domain}, {"admin", admin}}, body: scriptMoveAdmin}
}

// goBackTo reads scriptAdminState: the name the web admin had before the
// move to the name to, or "" when it is there already and no move is under
// way: a certificate that is missing then is no reason to change the name.
func goBackTo(state, to string) string {
	var now, from string
	for _, l := range strings.Split(state, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "admin":
			now = v
		case "from":
			from = v
		}
	}
	if from == "" || from == to {
		from = now
	}
	if from == to {
		return ""
	}
	return from
}
