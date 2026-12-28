package portal

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/mailer"
	"claudam/internal/store/pg"
)

// ask submits a request that is fine.
func (b *browser) ask(purpose string, software ...string) *answer {
	b.x.t.Helper()
	return b.do("POST", "/requests", map[string]any{"purpose": purpose, "software": append([]string{}, software...)})
}

// Asking for an environment, and taking it back (12 §6).
func TestRequests(t *testing.T) {
	x := newEnv(t)
	u, other := x.addUser(alice, password), x.addUser("bob"+"@example.com", password)
	b, o := x.browser().logIn(alice, password), x.browser().logIn("bob"+"@example.com", password)

	items := b.do("GET", "/software", nil).want(200, "", "").items()
	if len(items) == 0 || !slices.ContainsFunc(items, func(i map[string]any) bool { return i["name"] == "nodejs" && i["description"] != "" }) {
		t.Fatalf("%v", items)
	}
	for _, i := range items {
		want := "[]"
		if i["name"] == "meridian" {
			want = "[nodejs]"
		}
		if got := fmt.Sprint(i["requires"]); got != want || len(i) != 3 {
			t.Fatalf("%v", i)
		}
	}

	for name, c := range map[string]struct {
		body  map[string]any
		field string
	}{
		"no purpose":      {map[string]any{"software": []string{}}, "purpose"},
		"blank purpose":   {map[string]any{"purpose": " \n ", "software": []string{}}, "purpose"},
		"long purpose":    {map[string]any{"purpose": strings.Repeat("写", 501), "software": []string{}}, "purpose"},
		"control":         {map[string]any{"purpose": "a\x00b", "software": []string{}}, "purpose"},
		"no software":     {map[string]any{"purpose": "p"}, "software"},
		"unknown item":    {map[string]any{"purpose": "p", "software": []string{"nope"}}, "software"},
		"item twice":      {map[string]any{"purpose": "p", "software": []string{"nodejs", "nodejs"}}, "software"},
		"item alone":      {map[string]any{"purpose": "p", "software": []string{"meridian"}}, "software"},
		"wrong way round": {map[string]any{"purpose": "p", "software": []string{"meridian", "nodejs"}}, "software"},
		"something else":  {map[string]any{"purpose": "p", "software": []string{}, "user": other.ID}, "user"},
		"not a text":      {map[string]any{"purpose": 7, "software": []string{}}, "purpose"},
		"items as a text": {map[string]any{"purpose": "p", "software": "nodejs"}, "software"},
	} {
		if a := b.do("POST", "/requests", c.body); a.status != 400 {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		} else {
			a.field(c.field)
		}
	}
	if n := x.count(`SELECT count(*) FROM environment_requests`); n != 0 {
		t.Fatalf("%d requests stored", n)
	}

	purpose := strings.Repeat("写", 498) + "\n。"
	r := b.ask(" "+purpose+" ", "nodejs").want(201, "", "").object()
	if r["state"] != "Pending" || r["purpose"] != purpose || r["decidedAt"] != nil || r["environmentId"] != nil {
		t.Fatalf("%v", r)
	}
	id := r["id"].(string)
	b.ask("another").want(409, "Conflict", "RequestPending")
	if got := b.do("GET", "/requests", nil).want(200, "", "").items(); len(got) != 1 || got[0]["id"] != id {
		t.Fatalf("%v", got)
	}

	// Someone else neither sees nor withdraws it.
	if got := o.do("GET", "/requests", nil).want(200, "", "").items(); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	o.do("DELETE", "/requests/"+id, nil).want(404, "NotFound", "")
	o.do("DELETE", "/requests/req_none", nil).want(404, "NotFound", "")

	b.do("DELETE", "/requests/"+id, nil).want(204, "", "")
	b.do("DELETE", "/requests/"+id, nil).want(409, "Conflict", "AlreadyDecided")
	x.advance(time.Second)

	// What the operator answered.
	second := b.ask("again").want(201, "", "").object()["id"].(string)
	if _, err := x.e.DB.RejectRequest(x.e.Ctx, second, "写清楚一点", "token", x.now()); err != nil {
		t.Fatal(err)
	}
	b.do("DELETE", "/requests/"+second, nil).want(409, "Conflict", "AlreadyDecided")
	got := b.do("GET", "/requests", nil).want(200, "", "").items()
	if len(got) != 2 || got[0]["id"] != second || got[0]["state"] != "Rejected" || got[0]["reason"] != "写清楚一点" || got[0]["decidedAt"] == nil || got[1]["state"] != "Withdrawn" {
		t.Fatalf("%v", got)
	}

	// The operator hears of each, without the text; the audit has the
	// user and what came of it.
	if n := x.count(`SELECT count(*) FROM events WHERE code = 'CP_ENVIRONMENT_REQUESTED' AND details->>'user' = $1`, u.ID); n != 2 {
		t.Fatalf("%d events", n)
	}
	for result, want := range map[string]int{"submitted": 2, "refused": 3, "withdrawn": 1, "invalid": 12} {
		if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = $1 AND request_summary->>'result' = $2`, pg.Actor(u.ID), result); n != want {
			t.Errorf("%d audit records %q, want %d", n, result, want)
		}
	}
	for _, tb := range []string{"audit_log", "events"} {
		if n := x.count(`SELECT count(*) FROM ` + tb + ` r WHERE r::text LIKE '%写写%' OR r::text LIKE '%again%' OR r::text LIKE '%写清楚%'`); n != 0 {
			t.Errorf("the text of a request is in %s", tb)
		}
	}
	if strings.Contains(x.log.String(), "写写") {
		t.Error("the text of a request is in the log")
	}
}

// How many environments a user may have counts when they ask (12 §6); one
// being taken from them still counts, a deleted one does not.
func TestRequestLimit(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	b := x.browser().logIn(alice, password)
	x.addTenant("aaaa", u.ID, "Ready")
	b.ask("p").want(409, "Conflict", "TenantLimitReached")
	x.exec(`UPDATE tenants SET ownership_state = 'Transferring', transfer_started_at = now() WHERE id = 'aaaa'`)
	b.ask("p").want(409, "Conflict", "TenantLimitReached")
	x.exec(`UPDATE tenants SET ownership_state = 'Assigned', transfer_started_at = NULL, phase = 'Deleted' WHERE id = 'aaaa'`)

	// Many at once: one.
	var wg sync.WaitGroup
	got := make([]int, 6)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := x.browser()
			for k, v := range b.cookies {
				c.cookies[k] = v
			}
			got[i] = c.ask("p").status
		}()
	}
	wg.Wait()
	slices.Sort(got)
	if !slices.Equal(got, []int{201, 409, 409, 409, 409, 409}) {
		t.Fatalf("%v", got)
	}
	x.exec(`DELETE FROM environment_requests`)
	x.exec(`UPDATE users SET tenant_limit = 0`)
	b.ask("p").want(409, "Conflict", "TenantLimitReached")
}

// Users see what is on now, as plain text and nothing more.
func TestAnnouncements(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	x.browser().do("GET", "/announcements", nil).want(401, "Unauthorized", "")
	b := x.browser().logIn(alice, password)
	add := func(id string, from, to time.Duration) {
		a := pg.Announcement{ID: id, Title: "t-" + id, Body: "<b>" + id + "</b>\n2", StartsAt: x.now().Add(from), CreatedAt: x.now()}
		if to != 0 {
			at := x.now().Add(to)
			a.EndsAt = &at
		}
		if err := x.e.DB.CreateAnnouncement(x.e.Ctx, a, false); err != nil {
			t.Fatal(err)
		}
	}
	add("over", -2*time.Hour, -time.Hour)
	add("old", -2*time.Hour, 0)
	add("new", -time.Hour, time.Hour)
	add("later", time.Hour, 0)
	ids := func() string {
		var out []string
		for _, i := range b.do("GET", "/announcements", nil).want(200, "", "").items() {
			out = append(out, i["id"].(string))
		}
		return strings.Join(out, " ")
	}
	if got := ids(); got != "new old" {
		t.Fatal(got)
	}
	x.advance(time.Hour)
	if got := ids(); got != "later old" {
		t.Fatal(got)
	}
}

// Closing the account (12 §8.2): only with nothing left, with a fresh proof
// of identity and the own address; then everything of it is gone.
func TestCloseAccount(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, password)
	b, second := x.browser().logIn(alice, password), x.browser().logIn(alice, password)
	id := b.ask("my own words", "nodejs").want(201, "", "").object()["id"].(string)
	me := map[string]any{"confirm": strings.ToUpper(alice)}

	x.advance(11 * time.Minute)
	b.do("DELETE", "/me", me).want(403, "Forbidden", "ReauthRequired")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	b.do("DELETE", "/me", nil).field("confirm")
	b.do("DELETE", "/me", map[string]any{"confirm": "bob" + "@example.com"}).want(400, "ConfirmationRequired", "")
	b.do("DELETE", "/me", me).want(409, "Conflict", "OwnsTenants")
	if _, err := x.e.DB.RejectRequest(x.e.Ctx, id, "answer to my words", "token", x.now()); err != nil {
		t.Fatal(err)
	}

	x.addTenant("aaaa", u.ID, "Ready")
	b.do("DELETE", "/me", me).want(409, "Conflict", "OwnsTenants")
	x.exec(`UPDATE tenants SET ownership_state = 'Transferring', transfer_started_at = now() WHERE id = 'aaaa'`)
	b.do("DELETE", "/me", me).want(409, "Conflict", "OwnsTenants")
	// One that is coming to them, still another's.
	x.exec(`UPDATE tenants SET phase = 'Deleted' WHERE id = 'aaaa'`)
	x.addTenant("bbbb", x.addUser("bob"+"@example.com", "").ID, "Ready")
	x.exec(`UPDATE tenants SET ownership_state = 'Transferring', transfer_started_at = now(), next_owner_user_id = $1 WHERE id = 'bbbb'`, u.ID)
	b.do("DELETE", "/me", me).want(409, "Conflict", "OwnsTenants")
	x.exec(`UPDATE tenants SET next_owner_user_id = NULL WHERE id = 'bbbb'`)
	x.readOnly.Store(true)
	b.do("DELETE", "/me", me).want(503, "ReadOnly", "")
	x.readOnly.Store(false)
	if n := x.count(`SELECT count(*) FROM mail_outbox WHERE user_id = $1`, u.ID); n != 1 {
		t.Fatalf("%d mails waiting", n)
	}

	b.do("DELETE", "/me", me).want(204, "", "")
	if len(b.cookies) != 0 {
		t.Fatalf("cookies left: %v", b.cookies)
	}
	second.do("GET", "/me", nil).want(401, "Unauthorized", "")
	x.browser().do("POST", "/session", map[string]any{"email": alice, "password": password}).want(401, "Unauthorized", "")
	if n := x.count(`SELECT (SELECT count(*) FROM users WHERE id = $1) + (SELECT count(*) FROM user_sessions WHERE user_id = $1) + (SELECT count(*) FROM mail_outbox WHERE user_id = $1)
		+ (SELECT count(*) FROM tenants WHERE owner_user_id = $1)`, u.ID); n != 0 {
		t.Fatalf("%d rows left", n)
	}
	if n := x.count(`SELECT count(*) FROM environment_requests WHERE id = $1 AND user_id IS NULL AND state = 'Rejected'`, id); n != 1 {
		t.Fatal("the old request is not there without its user")
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = $1 AND method = 'DELETE' AND result_status = 204 AND request_summary->>'result' = 'closed'`, pg.Actor(u.ID)); n != 1 {
		t.Fatalf("%d audit records", n)
	}
	x.nowhere("my own words", "answer to my words", alice)
	if m := x.take(p); len(m) != 0 {
		t.Fatalf("a mail to a closed account: %+v", m)
	}

	// The address is free again.
	x.exec(`UPDATE portal_settings SET registration_open = true`)
	b.register(alice).want(202, "", "")
	if m := x.take(p); len(m) != 1 || !strings.Contains(m[0].Text, "/register/complete#") {
		t.Fatalf("%+v", m)
	}
}

// Disabling ends everything at once, also what was under way (12 §6).
func TestDisabled(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, password)
	b := x.browser().logIn(alice, password)
	x.browser().do("POST", "/password-resets", map[string]any{"email": alice}).want(202, "", "")
	m := x.take(p)
	if len(m) != 1 {
		t.Fatalf("%+v", m)
	}
	set := func(on bool) {
		t.Helper()
		if _, err := x.e.DB.PatchUser(x.e.Ctx, u.ID, pg.UserPatch{Disabled: &on, At: x.now()}); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	x.s.Forget(u.ID)
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")
	x.browser().do("POST", "/session", map[string]any{"email": alice, "password": password}).want(403, "Forbidden", "AccountDisabled")
	set(false)
	// Enabled again: the old session and the old link stay dead.
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")
	x.browser().do("POST", "/password-resets/complete", map[string]any{"token": tokenIn(t, m[0]), "password": "another " + password}).field("token")
	x.browser().logIn(alice, password)
}

func tokenIn(t *testing.T, m mailer.Mail) string {
	t.Helper()
	_, rest, ok := strings.Cut(m.Text, "#")
	if !ok {
		t.Fatalf("no link in %q", m.Text)
	}
	token, _, _ := strings.Cut(rest, "\n")
	return token
}
