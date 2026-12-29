package tenants_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The Meridian port and its keys (docs/13; 06 M14 rows A and C).

func ptr[T any](v T) *T { return &v }

func meridian(port int) tenants.PortSetting {
	return tenants.PortSetting{Port: port, Protocol: tenants.ProtocolHTTP, Meridian: ptr(true)}
}

// withMeridian is a delivered tenant of user a with a Meridian on 3456;
// user b exists.
func withMeridian(t *testing.T) (*ctltest.Env, string) {
	t.Helper()
	e, id := svcReady(t)
	e.AddUser("a", 1)
	e.AddUser("b", 1)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3456)}); err != nil {
		t.Fatal(err)
	}
	setOwner(t, e, id, who("a"), false)
	return e, id
}

// holder is the service as a logged-in user may use it.
func holder(e *ctltest.Env, user string) *tenants.Service {
	return e.Tenants.For(tenants.Holder{UserID: user, Session: user + "-s", Audit: func(key string) pg.Audit {
		return pg.Audit{Method: "TEST", Path: key, ResultStatus: 200, Actor: pg.Actor(user)}
	}})
}

func newKey(t *testing.T, e *ctltest.Env, id, name string) (tenants.MeridianKey, string) {
	t.Helper()
	k, value, err := e.Tenants.CreateMeridianKey(e.Ctx, id, name)
	if err != nil {
		t.Fatal(err)
	}
	return k, value
}

// call is what the entrance says to a key: 404, 401 or 200.
func call(e *ctltest.Env, id string, port int, keys ...string) int {
	switch found, fits := e.Routes.KeyFits(core.IDKey(id), port, keys...); {
	case !found:
		return 404
	case !fits:
		return 401
	}
	return 200
}

func wantCall(t *testing.T, e *ctltest.Env, what, id string, want int, key string) {
	t.Helper()
	if got := call(e, id, 3456, key); got != want {
		t.Fatalf("%s: %d, want %d", what, got, want)
	}
	// The full read agrees with what the change stored.
	if err := e.Routes.Reload(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if got := call(e, id, 3456, key); got != want {
		t.Fatalf("%s: %d after a full read, want %d", what, got, want)
	}
}

func keyCount(e *ctltest.Env, id string) int {
	return e.Count(`SELECT count(*) FROM meridian_keys WHERE tenant_id = $1`, id)
}

func TestMarkMeridian(t *testing.T) {
	e, id := svcReady(t)
	set := func(list ...tenants.PortSetting) error {
		_, err := e.Tenants.SetServicePorts(e.Ctx, id, list)
		return err
	}
	at := func(p tenants.PortSetting, fn func(*tenants.PortSetting)) tenants.PortSetting { fn(&p); return p }
	for name, c := range map[string]struct {
		list  []tenants.PortSetting
		field string
	}{
		"two":      {[]tenants.PortSetting{meridian(3456), meridian(3457)}, "ports[1].meridian"},
		"protocol": {[]tenants.PortSetting{at(meridian(3456), func(p *tenants.PortSetting) { p.Protocol = "h2c" })}, "ports[0].protocol"},
		"plain":    {[]tenants.PortSetting{at(meridian(3456), func(p *tenants.PortSetting) { p.PlainHTTP = true })}, "ports[0].plainHttp"},
		"held":     {[]tenants.PortSetting{{Port: 8080, Protocol: "http", Held: ptr(true)}}, "ports[0].held"},
	} {
		if re := wantCode(t, set(c.list...), resources.CodeSchemaInvalidValue); re.Details["field"] != c.field {
			t.Errorf("%s: field %v, want %s", name, re.Details["field"], c.field)
		}
	}

	// An open port is marked afterwards: publish the protected port to the host.
	if err := set(ports(3456, 8080)...); err != nil {
		t.Fatal(err)
	}
	gen := e.Gen(id)
	if call(e, id, 3456, "") != 404 {
		t.Fatal("an ordinary port asks for a key")
	}
	if err := set(meridian(3456), ports(8080)[0]); err != nil || e.Gen(id) != gen+1 {
		t.Fatalf("%v, generation %d, was %d", err, e.Gen(id), gen)
	}
	_, value := newKey(t, e, id, "k")
	want := []tenants.ServicePort{{Port: 3456, Protocol: "http", Meridian: true}, {Port: 8080, Protocol: "http"}}
	if got := e.Tenant(id).Services; !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}

	// Not saying anything about the mark leaves it; taking it away would
	// open the port to everybody.
	if err := set(ports(3456, 8080)...); err != nil || !e.Tenant(id).Services[0].Meridian {
		t.Fatalf("%v %+v", err, e.Tenant(id).Services)
	}
	wantCall(t, e, "mark kept", id, 200, value)
	if r, _ := reasonOf(t, set(at(meridian(3456), func(p *tenants.PortSetting) { p.Meridian = ptr(false) }))); r != tenants.ReasonMeridianPort {
		t.Fatalf("reason %s", r)
	}
	if re := wantCode(t, set(tenants.PortSetting{Port: 3456, Protocol: "https"}), resources.CodeSchemaInvalidValue); re.Details["field"] != "ports[0].protocol" {
		t.Fatalf("%v", re.Details)
	}

	// A note is no reason to end the keys; another port is.
	if err := set(at(meridian(3456), func(p *tenants.PortSetting) { p.Note = "n" })); err != nil || keyCount(e, id) != 1 {
		t.Fatalf("%v, %d keys", err, keyCount(e, id))
	}
	if err := set(meridian(8080)); err != nil || keyCount(e, id) != 0 {
		t.Fatalf("%v, %d keys", err, keyCount(e, id))
	}
	if call(e, id, 3456, value) != 404 || call(e, id, 8080, value) != 401 {
		t.Fatal("the key outlived its port")
	}

	// What the operator sees.
	newKey(t, e, id, "k")
	v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id))
	if err != nil || v.MeridianKeys == nil || v.MeridianKeys.Count != 1 || v.MeridianKeys.LastUsedAt != nil {
		t.Fatalf("%v %+v", err, v.MeridianKeys)
	}
	if err := set(); err != nil || keyCount(e, id) != 0 {
		t.Fatalf("%v, %d keys", err, keyCount(e, id))
	}
	if v, err = e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id)); err != nil || v.MeridianKeys != nil {
		t.Fatalf("%v %+v", err, v.MeridianKeys)
	}
}

func TestFreezeMeridian(t *testing.T) {
	e, id := withMeridian(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3456), ports(8080)[0]}); err != nil {
		t.Fatal(err)
	}
	k, value := newKey(t, e, id, "k")
	gen := e.Gen(id)
	for range 2 {
		if err := e.Tenants.FreezeMeridian(e.Ctx, id, true); err != nil {
			t.Fatal(err)
		}
		wantCall(t, e, "frozen", id, 404, value)
	}
	if open(e, id, 3456) != "" || open(e, id, 8080) == "" || keyCount(e, id) != 1 || e.Gen(id) != gen {
		t.Fatalf("%q %q", open(e, id, 3456), open(e, id, 8080))
	}
	// No key comes to an entrance that is closed; one can still be looked at
	// and deleted. A list that says nothing about it does not open it.
	if _, _, err := e.Tenants.CreateMeridianKey(e.Ctx, id, "x"); reasonIs(t, err) != tenants.ReasonNoMeridianPort {
		t.Fatal(err)
	}
	if _, _, err := e.Tenants.RotateMeridianKey(e.Ctx, id, k.ID); reasonIs(t, err) != tenants.ReasonNoMeridianPort {
		t.Fatal(err)
	}
	if _, got, err := e.Tenants.RevealMeridianKey(e.Ctx, id, k.ID); err != nil || got != value {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3456)}); err != nil {
		t.Fatal(err)
	}
	wantCall(t, e, "still frozen", id, 404, value)
	if err := e.Tenants.FreezeMeridian(e.Ctx, id, false); err != nil {
		t.Fatal(err)
	}
	wantCall(t, e, "open again", id, 200, value)
	if err := e.Tenants.FreezeMeridian(e.Ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.DeleteMeridianKey(e.Ctx, id, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports()); err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.FreezeMeridian(e.Ctx, id, false); reasonIs(t, err) != tenants.ReasonNoMeridianPort {
		t.Fatal(err)
	}
	if err := e.Tenants.FreezeMeridian(e.Ctx, "zzzzzz", true); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestMeridianKeys(t *testing.T) {
	e, id := withMeridian(t)
	k, value := newKey(t, e, id, "  我的编辑器 ")
	if !regexp.MustCompile(`^cm_[A-Za-z0-9_-]{43}$`).MatchString(value) || !regexp.MustCompile(`^mk_[0-9a-f]{20}$`).MatchString(k.ID) ||
		k.Name != "我的编辑器" || k.Suffix != value[len(value)-4:] || k.RotatedAt != nil || k.LastUsedAt != nil {
		t.Fatalf("%+v", k)
	}
	wantCall(t, e, "new", id, 200, value)
	for what, key := range map[string]string{"none": "", "prefix": "cm_", "cut": value[:len(value)-1], "longer": value + "x", "case": strings.ToUpper(value)} {
		wantCall(t, e, what, id, 401, key)
	}
	if call(e, id, 3456, "sk-ant-x", value) != 200 || call(e, id, 3456, "a", "b") != 401 || call(e, id, 9000, value) != 404 {
		t.Fatal("two headers, or another port")
	}

	// Names.
	for _, name := range []string{"", " \u3000", strings.Repeat("长", 49), "a\nb", "a\x00b", "\xff"} {
		if _, _, err := e.Tenants.CreateMeridianKey(e.Ctx, id, name); wantCode(t, err, resources.CodeSchemaInvalidValue).Details["field"] != "name" {
			t.Fatalf("%q: %v", name, err)
		}
	}
	e.Advance(time.Second)
	newKey(t, e, id, strings.Repeat("长", 48))
	newKey(t, e, id, "我的编辑器") // the same name again

	// Rotated: the old value is gone at once, the record stays.
	r, second, err := e.Tenants.RotateMeridianKey(e.Ctx, id, k.ID)
	if err != nil || r.ID != k.ID || r.Name != k.Name || r.RotatedAt == nil || second == value || r.Suffix != second[len(second)-4:] {
		t.Fatalf("%v %+v", err, r)
	}
	wantCall(t, e, "old value", id, 401, value)
	wantCall(t, e, "new value", id, 200, second)
	if got, shown, err := e.Tenants.RevealMeridianKey(e.Ctx, id, k.ID); err != nil || shown != second || got.ID != k.ID {
		t.Fatalf("%v %+v", err, got)
	}

	// The list: newest first. Nothing in the row says the key.
	list, err := tenants.MeridianKeys(e.Ctx, e.DB.Pool, id)
	if err != nil || len(list) != 3 || list[2].ID != k.ID {
		t.Fatalf("%v %+v", err, list)
	}
	var row string
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT k::text || encode(k.key_ct, 'escape') FROM meridian_keys k WHERE id = $1`, k.ID).Scan(&row); err != nil || strings.Contains(row, second[3:]) {
		t.Fatalf("%v: the row holds the key", err)
	}

	// Deleted.
	if err := e.Tenants.DeleteMeridianKey(e.Ctx, id, k.ID); err != nil {
		t.Fatal(err)
	}
	wantCall(t, e, "deleted", id, 401, second)
	for name, err := range map[string]error{
		"delete": e.Tenants.DeleteMeridianKey(e.Ctx, id, k.ID),
		"rotate": third(e.Tenants.RotateMeridianKey(e.Ctx, id, k.ID)),
		"reveal": third(e.Tenants.RevealMeridianKey(e.Ctx, id, k.ID)),
	} {
		if !errors.Is(err, pg.ErrNotFound) {
			t.Errorf("%s of a deleted key: %v", name, err)
		}
	}
}

func third[A, B any](_ A, _ B, err error) error { return err }

// Ten keys and no more, also when two come at once.
func TestMeridianKeyLimit(t *testing.T) {
	e, id := withMeridian(t)
	for range tenants.MaxMeridianKeys - 1 {
		newKey(t, e, id, "k")
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { _, _, errs[i] = holder(e, "a").CreateMeridianKey(e.Ctx, id, "last") })
	}
	wg.Wait()
	made := 0
	for _, err := range errs {
		if err == nil {
			made++
		} else if reasonIs(t, err) != tenants.ReasonKeyLimit {
			t.Fatal(err)
		}
	}
	if made != 1 || keyCount(e, id) != tenants.MaxMeridianKeys {
		t.Fatalf("%d made, %d keys", made, keyCount(e, id))
	}
}

// When a key was used is written once a minute, for the value it has now.
func TestMeridianKeyUses(t *testing.T) {
	e, id := withMeridian(t)
	used := func(i int) *time.Time {
		t.Helper()
		if err := e.Routes.SaveUses(e.Ctx); err != nil {
			t.Fatal(err)
		}
		list, err := tenants.MeridianKeys(e.Ctx, e.DB.Pool, id)
		if err != nil {
			t.Fatal(err)
		}
		return list[i].LastUsedAt
	}
	k, value := newKey(t, e, id, "k")
	call(e, id, 3456, "cm_wrong")
	if used(0) != nil {
		t.Fatal("a wrong key counts")
	}
	call(e, id, 3456, value)
	first := used(0)
	if first == nil || time.Since(*first) > time.Minute || !used(0).Equal(*first) {
		t.Fatalf("%v", first)
	}
	v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id))
	if err != nil || v.MeridianKeys.LastUsedAt == nil || !v.MeridianKeys.LastUsedAt.Equal(*first) {
		t.Fatalf("%v %+v", err, v.MeridianKeys)
	}
	// Used, then rotated before it was written: that was the old value.
	call(e, id, 3456, value)
	e.Advance(time.Minute)
	if _, _, err := e.Tenants.RotateMeridianKey(e.Ctx, id, k.ID); err != nil {
		t.Fatal(err)
	}
	if at := used(0); at != nil {
		t.Fatalf("a new value was used at %v", at)
	}
}

// A user works on the keys of their own tenants only, and what they do is
// recorded with the key's id (13 §4).
func TestMeridianKeysHolder(t *testing.T) {
	e, id := withMeridian(t)
	mine := holder(e, "a")
	k, _, err := mine.CreateMeridianKey(e.Ctx, id, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := mine.RevealMeridianKey(e.Ctx, id, k.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.Count(`SELECT count(*) FROM audit_log WHERE method = 'TEST' AND path = $1`, k.ID); n != 2 {
		t.Fatalf("%d records", n)
	}
	refused := func(what string, s *tenants.Service, want error) {
		t.Helper()
		for name, err := range map[string]error{
			"create": third(s.CreateMeridianKey(e.Ctx, id, "x")),
			"rotate": third(s.RotateMeridianKey(e.Ctx, id, k.ID)),
			"reveal": third(s.RevealMeridianKey(e.Ctx, id, k.ID)),
			"delete": s.DeleteMeridianKey(e.Ctx, id, k.ID),
		} {
			if !errors.Is(err, want) {
				t.Errorf("%s, %s: %v", what, name, err)
			}
		}
	}
	refused("not theirs", holder(e, "b"), pg.ErrNotFound)
	// A key of another tenant is not found under this one.
	r2, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "second", Count: 1})
	if err != nil || r2.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r2)
	}
	if err := mine.DeleteMeridianKey(e.Ctx, r2.Tenants[0].ID, k.ID); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
	setOwner(t, e, id, who("b"), true)
	refused("handed over", mine, pg.ErrNotFound)
	refused("not taken over yet", holder(e, "b"), pg.ErrNotFound)
	if keyCount(e, id) != 0 {
		t.Fatal("a key outlived the hand-over")
	}
	if n := e.Count(`SELECT count(*) FROM audit_log WHERE method = 'TEST'`); n != 2 {
		t.Fatalf("%d records", n)
	}
}

// What ends keys and closes the entrance (13 §5), row by row.
func TestMeridianKeysEnd(t *testing.T) {
	t.Run("user disabled", func(t *testing.T) {
		e, id := withMeridian(t)
		_, value := newKey(t, e, id, "k")
		disable(t, e, "b", true)
		e.Routes.RefreshOwner(e.Ctx, "b")
		wantCall(t, e, "another user", id, 200, value)
		disable(t, e, "a", true)
		if keyCount(e, id) != 0 {
			t.Fatal("keys left")
		}
		e.Routes.RefreshOwner(e.Ctx, "a")
		wantCall(t, e, "disabled", id, 404, value)
		disable(t, e, "a", false)
		e.Routes.RefreshOwner(e.Ctx, "a")
		wantCall(t, e, "enabled again", id, 401, value)
		_, value = newKey(t, e, id, "k")
		wantCall(t, e, "a new key", id, 200, value)
	})
	t.Run("handed over", func(t *testing.T) {
		e, id := withMeridian(t)
		_, value := newKey(t, e, id, "k")
		setOwner(t, e, id, nil, true)
		if keyCount(e, id) != 0 || len(e.Tenant(id).Services) != 0 {
			t.Fatalf("%d keys, %+v", keyCount(e, id), e.Tenant(id).Services)
		}
		wantCall(t, e, "handed over", id, 404, value)
	})
	t.Run("work VM made again", func(t *testing.T) {
		e, id := withMeridian(t)
		_, value := newKey(t, e, id, "k")
		if _, err := e.Tenants.RebuildGateway(e.Ctx, id, ""); err != nil {
			t.Fatal(err)
		}
		wantCall(t, e, "gateway made again", id, 200, value)
		reset(t, e, id)
		if keyCount(e, id) != 0 || !e.Tenant(id).Services[0].Meridian {
			t.Fatal("keys left, or the mark gone")
		}
		wantCall(t, e, "work VM made again", id, 401, value)
	})
	t.Run("deleted", func(t *testing.T) {
		e, id := withMeridian(t)
		k, value := newKey(t, e, id, "k")
		if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
			t.Fatal(err)
		}
		wantCall(t, e, "pending deletion", id, 404, value)
		if err := third(e.Tenants.RotateMeridianKey(e.Ctx, id, k.ID)); wantCode(t, err, resources.CodeConflict) == nil || keyCount(e, id) != 1 {
			t.Fatal(err)
		}
		if _, err := e.Tenants.Undelete(e.Ctx, id); err != nil {
			t.Fatal(err)
		}
		wantCall(t, e, "undeleted", id, 200, value)
		if _, err := e.Tenants.Destroy(e.Ctx, id, time.Second); err != nil {
			t.Fatal(err)
		}
		e.Advance(2 * time.Second)
		if err := e.Tenants.ExpireDeletions(e.Ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.Status.OnPurged(e.Ctx, "metal-a", resources.KindTenant, id); err != nil {
			t.Fatal(err)
		}
		if keyCount(e, id) != 0 {
			t.Fatal("keys left after the purge")
		}
		wantCall(t, e, "purged", id, 404, value)
	})
}

// After a change that cannot be read back, the old key must not go on
// working (13 §5).
func TestMeridianKeysFailClosed(t *testing.T) {
	e, id := withMeridian(t)
	k, value := newKey(t, e, id, "k")
	_, other := newKey(t, e, id, "other")
	// The refresh reads resources, which deleting a key does not.
	e.Exec(`ALTER TABLE resources RENAME TO resources_away`)
	if err := e.Tenants.DeleteMeridianKey(e.Ctx, id, k.ID); err != nil {
		t.Fatal(err)
	}
	if call(e, id, 3456, value) != 404 || call(e, id, 3456, other) != 404 {
		t.Fatal("reachable although the table is not known to be right")
	}
	e.Exec(`ALTER TABLE resources_away RENAME TO resources`)
	if err := e.Routes.Reload(e.Ctx); err != nil || call(e, id, 3456, value) != 401 || call(e, id, 3456, other) != 200 {
		t.Fatalf("%v", err)
	}
}

// After a restore or a takeover no port is open that nobody has said is
// ordinary (13 §5, 08 rule 8.19).
func TestDistrustEntrances(t *testing.T) {
	e, id := withMeridian(t)
	all := []tenants.PortSetting{meridian(3456), {Port: 8080, Protocol: "h2c", Note: "n"}, {Port: 9000, Protocol: "http"}, {Port: 9001, Protocol: "http"}}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, all); err != nil {
		t.Fatal(err)
	}
	_, value := newKey(t, e, id, "k")
	tx, err := e.DB.Pool.Begin(e.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tenants.DistrustEntrances(e.Ctx, tx), tx.Commit(e.Ctx), e.Routes.Reload(e.Ctx)); err != nil {
		t.Fatal(err)
	}
	if keyCount(e, id) != 0 || open(e, id, 8080, 9000, 9001) != "" {
		t.Fatalf("%d keys, open: %s", keyCount(e, id), open(e, id, 8080, 9000, 9001))
	}
	wantCall(t, e, "old key", id, 401, value)

	// The operator goes through them: an ordinary one, and one that is not
	// said anything about; then the third turns out to be the Meridian.
	all[1].Held = ptr(false)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, all); err != nil {
		t.Fatal(err)
	}
	if open(e, id, 8080) == "" || open(e, id, 9000, 9001) != "" {
		t.Fatalf("%+v", e.Tenant(id).Services)
	}
	if v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id)); err != nil || v.Ports[1].Held || !v.Ports[2].Held || !v.Ports[3].Held {
		t.Fatalf("%v %+v", err, v)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{all[1], meridian(9000), all[3]}); err != nil {
		t.Fatal(err)
	}
	want := []tenants.ServicePort{{Port: 8080, Protocol: "h2c", Note: "n"}, {Port: 9000, Protocol: "http", Meridian: true}, {Port: 9001, Protocol: "http", Held: true}}
	if got := e.Tenant(id).Services; !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	if call(e, id, 9000, "") != 401 || open(e, id, 9001) != "" {
		t.Fatal("a marked port asks for a key, one still held is closed")
	}
}

// Closing a port revokes the user's keys, but the VM can still be listening.
func TestMeridianReservation(t *testing.T) {
	e, id := withMeridian(t)
	set := func(list ...tenants.PortSetting) error {
		_, err := e.Tenants.SetServicePorts(e.Ctx, id, list)
		return err
	}
	for _, change := range [][]tenants.PortSetting{nil, {meridian(3457)}, nil} {
		if err := set(change...); err != nil {
			t.Fatal(err)
		}
		if why, _ := reasonOf(t, set(ports(3456)...)); why != tenants.ReasonMeridianPort {
			t.Fatal(why)
		}
		if open(e, id, 3456) != "" {
			t.Fatal("ordinary route to reserved port")
		}
	}
	// Even an inconsistent row must not get into a fresh route snapshot.
	e.Exec(`UPDATE tenants SET service_ports='[{"port":3456,"protocol":"http"}]' WHERE id=$1`, id)
	if err := e.Routes.Reload(e.Ctx); err != nil || open(e, id, 3456) != "" {
		t.Fatal("unsafe route reload", err)
	}
	if err := set(meridian(3456)); err != nil {
		t.Fatal(err)
	}
	if err := set(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if why, _ := reasonOf(t, set(ports(3456)...)); why != tenants.ReasonMeridianPort {
		t.Fatal(why)
	}
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	if err := set(ports(3456)...); err != nil {
		t.Fatal(err)
	}
}

// Existing work VMs keep their routes and keys across a control upgrade,
// routine operator edits and a subsequent Ready report.
func TestMeridianAlreadyDelivered(t *testing.T) {
	e, id := svcReady(t)
	// A row as it would be after upgrading from migration 20.
	e.Exec(`UPDATE tenants SET meridian_ready_inc=NULL WHERE id=$1`, id)
	e.AddUser("a", 1)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3456)}); err != nil {
		t.Fatal(err)
	}
	setOwner(t, e, id, who("a"), false)
	_, userKey := newKey(t, e, id, "existing")
	e.PutSoftware("meridian", resources.MeridianInstaller(0), resources.MeridianVerify)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3456), ports(8080)[0]}); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	e.WantPhase(id, tenants.Ready, "")
	wantCall(t, e, "existing key", id, 200, userKey)
	if e.Tenant(id).MeridianReadyInc != nil || e.Spec(id).Work.Meridian != nil ||
		e.Count(`SELECT count(*) FROM meridian_ports WHERE tenant_id=$1`, id) != 0 ||
		e.Count(`SELECT count(*) FROM secrets WHERE name=$1`, core.MeridianSecretName(id)) != 0 {
		t.Fatal("enrolled a previously delivered VM")
	}
	if open(e, id, 8080) == "" {
		t.Fatal("ordinary route was suspended")
	}
	// A separately requested replacement is a new VM.
	e.SetAgentRevision("metal-a", resources.RevisionMeridian)
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if e.Tenant(id).MeridianReadyInc == nil || e.Spec(id).Work.Meridian == nil ||
		e.Count(`SELECT count(*) FROM meridian_ports WHERE tenant_id=$1 AND port=3456`, id) != 1 {
		t.Fatal("new work VM lacks protection")
	}
}

func TestManagedMeridian(t *testing.T) {
	e, id := withMeridian(t)
	e.PutSoftware("meridian", resources.MeridianInstaller(0), resources.MeridianVerify)
	e.SetAgentRevision("metal-a", resources.RevisionMeridian-1)
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err == nil {
		t.Fatal("old agent accepted")
	}
	e.SetAgentRevision("metal-a", resources.RevisionMeridian)
	var prev, prevTag string
	for range 2 {
		if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
			t.Fatal(err)
		}
		spec := e.Spec(id)
		if spec.Work.Meridian == nil || spec.Work.Meridian.Port != 3456 || minRev(t, e, id) != resources.RevisionMeridian {
			t.Fatal("missing managed instance")
		}
		if _, ok := e.Routes.MeridianAt(id); ok {
			t.Fatal("sent the new credential before replacement")
		}
		e.Deliver("metal-a")
		reportManaged(e, id)
		_, tag, d, ok := e.Routes.SubscriptionTarget(id)
		if !ok || tag == "" || !d.Valid() || prev == d.Key || tag == prevTag {
			t.Fatal("missing or reused instance credential")
		}
		if d.PrivateKey != "" || d.Cert != "" {
			t.Fatal("route snapshot retained the server key pair")
		}
		if strings.Contains(spec.Work.Software[1].Script, d.Key) || e.Count(`SELECT count(*) FROM resources WHERE name=$1 AND strpos(spec::text,$2)>0`, id, d.Key) != 0 {
			t.Fatal("key in declaration")
		}
		_, userKey := newKey(t, e, id, "model")
		if k, found, fits := e.Routes.Authorize(core.IDKey(id), 3456, tag, userKey); !found || !fits || k != d {
			t.Fatal("origin authorization failed")
		}
		if k, _, fits := e.Routes.Authorize(core.IDKey(id), 3456, tag+"wrong", userKey); fits || k.Valid() {
			t.Fatal("stale target accepted")
		}
		if k, _, fits := e.Routes.Authorize(core.IDKey(id), 3456, tag, d.Key); fits || k.Valid() {
			t.Fatal("origin key accepted as user key")
		}
		prev, prevTag = d.Key, tag
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{meridian(3457)}); err == nil {
		t.Fatal("moved managed credential to another port")
	}
	e.Exec(`UPDATE secrets SET purged_at=now() WHERE name=$1`, core.MeridianSecretName(id))
	if err := e.Routes.Reload(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Routes.MeridianAt(id); ok {
		t.Fatal("anonymous fallback")
	}
}
