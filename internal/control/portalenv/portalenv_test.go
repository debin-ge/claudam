package portalenv

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/portal"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// The table of 12 §6, both columns, every phase.
func TestStates(t *testing.T) {
	want := map[string][2]string{
		tenants.Unschedulable:   {"Queued", "Queued"},
		tenants.Requested:       {"Preparing", "Preparing"},
		tenants.Scheduled:       {"Preparing", "Preparing"},
		tenants.Declared:        {"Preparing", "Preparing"},
		tenants.ProxySwapping:   {"Preparing", "Preparing"},
		tenants.Converging:      {"Preparing", "Updating"},
		tenants.Updating:        {"Preparing", "Updating"},
		tenants.Ready:           {"Ready", "Ready"},
		tenants.Degraded:        {"Problem", "Problem"},
		tenants.Blocked:         {"Problem", "Problem"},
		tenants.Failed:          {"Problem", "Problem"},
		tenants.PendingDeletion: {"Closing", "Closing"},
		tenants.Deleting:        {"Deleting", "Deleting"},
		tenants.Deleted:         {"", ""},
		tenants.Purged:          {"", ""},
	}
	for _, p := range tenants.Phases {
		w, ok := want[p]
		if _, has := states[p]; !ok || !has {
			t.Errorf("phase %s has no row", p)
		}
		if got := [2]string{stateOf(p, false), stateOf(p, true)}; got != w {
			t.Errorf("%s: %q, want %q", p, got, w)
		}
	}
	if len(states) != len(tenants.Phases) {
		t.Errorf("%d rows for %d phases", len(states), len(tenants.Phases))
	}
}

// The table of 12 §7, for every state and reason of 03 §4.6.
func TestAccessStates(t *testing.T) {
	// What each state gives a delivered environment whose VM runs.
	want := map[string]string{
		resources.AccountActive:     "Connectable",
		resources.AccountPending:    "Preparing",
		resources.AccountFailed:     "Unavailable",
		resources.AccountInactive:   "Unavailable", // but for one reason
		tenants.AccessNoKey:         "Unavailable",
		tenants.AccessNoAccessPoint: "Unavailable",
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []string `yaml:"enum"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(apidoc.Public, &doc); err != nil {
		t.Fatal(err)
	}
	listed := doc.Components.Schemas["Access"].Properties["state"].Enum
	if len(listed) == 0 {
		t.Fatal("the admin API lists no access states")
	}
	for state := range resources.AccountStateReasons {
		if !slices.Contains(listed, state) {
			listed = append(listed, state)
		}
	}
	for _, state := range listed {
		w, ok := want[state]
		if !ok {
			t.Errorf("state %s has no row", state)
			continue
		}
		reasons := append([]string{""}, resources.AccountStateReasons[state]...)
		if state == resources.AccountInactive {
			reasons = append(reasons, tenants.AccessPendingDeletion, tenants.AccessDeleting, tenants.AccessNotDelivered, tenants.AccessWaitingForHostKey, tenants.AccessNoPlatformKey)
		}
		for _, reason := range reasons {
			w := w
			if reason == tenants.AccessWaitingForHostKey {
				w = "Preparing"
			}
			if got := accessOf(true, true, state, reason); got != w {
				t.Errorf("%s/%s: %s, want %s", state, reason, got, w)
			}
			if w == "Connectable" {
				w = "Unavailable"
			}
			if got := accessOf(true, false, state, reason); got != w {
				t.Errorf("%s/%s, not running: %s, want %s", state, reason, got, w)
			}
			if got := accessOf(false, true, state, reason); got != "Preparing" {
				t.Errorf("%s/%s, not delivered: %s", state, reason, got)
			}
		}
	}
}

const host = "metal-a"

// Values that must not reach a user, wherever they are stored (12 §2.2).
const (
	markNote   = "note-5c1d"
	markReason = "Reason5c1d"
)

type env struct {
	t *testing.T
	e *ctltest.Env
	s *Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := ctltest.New(t, 3, 4)
	e.AddHost(host, 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddGatewayTemplate(host, ctltest.GatewayTemplate, 1, 4)
	e.CreateAccessPoint(host, 1)
	e.AddUser("a", 5)
	e.AddUser("b", 5)
	return &env{t: t, e: e, s: &Service{DB: e.DB, Vault: e.Vault, Tenants: e.Tenants}}
}

// tenant makes one of the user's, scheduled if there is a proxy.
func (x *env) tenant(key, user string) string {
	x.t.Helper()
	r, err := x.e.Sched.Provision(x.e.Ctx, scheduler.Request{Key: key, Count: 1, Note: markNote})
	if err != nil {
		x.t.Fatal(err)
	}
	id := r.Tenants[0].ID
	if _, err := x.e.Tenants.SetOwner(x.e.Ctx, id, &user); err != nil {
		x.t.Fatal(err)
	}
	return id
}

// report sends a status of the tenant as its agent would.
func (x *env) report(id, phase string, edit func(st *resources.TenantStatus)) {
	x.t.Helper()
	x.e.Deliver(host)
	spec, gen := x.e.Spec(id), x.e.Gen(id)
	st := resources.TenantStatus{CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: phase, Conditions: []resources.Condition{}},
		Work: &resources.WorkStatus{Incarnation: spec.Work.Incarnation, Power: "running"}}
	if edit != nil {
		edit(&st)
	}
	x.e.ReportStatus(host, resources.KindTenant, id, gen, phase, st)
}

func hostKey(t testing.TB) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// ready reports the tenant delivered and its account active.
func (x *env) ready(id string) {
	x.t.Helper()
	key := hostKey(x.t)
	x.report(id, resources.TenantReady, func(st *resources.TenantStatus) {
		st.EverReady, st.EgressIP, st.Work.SSHHostKeys = true, "198.51.100.77", []string{key}
	})
	x.e.Deliver(host)
	x.account(id, resources.AccountActive, "")
}

func (x *env) account(id, state, reason string) {
	x.t.Helper()
	x.e.ReportAccessPoint(host, resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: "Ready"},
		Accounts: []resources.AccessAccountState{{Tenant: id, State: state, Reason: reason}}})
}

// see reads an environment and checks that nothing leaks.
func (x *env) see(user, id string) portal.Environment {
	x.t.Helper()
	v, err := x.s.Environment(x.e.Ctx, user, id)
	if err != nil {
		x.t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	for _, mark := range []string{markNote, markReason, host, "1.2.3.", "10.200.", ctltest.GatewayTemplate, "PRIVATE KEY"} {
		if strings.Contains(string(b), mark) {
			x.t.Errorf("the answer has %q: %s", mark, b)
		}
	}
	list, err := x.s.Environments(x.e.Ctx, user)
	if err != nil {
		x.t.Fatal(err)
	}
	if i := slices.IndexFunc(list, func(o portal.Environment) bool { return o.ID == id }); i < 0 || !reflect.DeepEqual(list[i], v) {
		x.t.Errorf("the list has %+v, alone it is %+v", list, v)
	}
	return v
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// One environment from the queue to its end.
func TestEnvironment(t *testing.T) {
	x := newEnv(t)
	x.e.DeleteSoftware("meridian")
	id := x.tenant("k1", "a")

	// Nothing is known of one in the queue, not even its size or what will
	// be installed.
	want := portal.Environment{ID: id, State: "Queued", Software: []string{}, Access: portal.EnvironmentAccess{State: "Preparing"}, Services: []portal.EnvironmentService{}}
	if v := x.see("a", id); !reflect.DeepEqual(v, want) {
		t.Fatalf("%+v, want %+v", v, want)
	}

	x.e.AddProxies(10, 3)
	if err := x.e.Sched.Reschedule(x.e.Ctx); err != nil {
		t.Fatal(err)
	}
	v := x.see("a", id)
	if v.State != "Preparing" || v.Power != nil || v.EgressIP != nil || v.DeliveredAt != nil ||
		v.Resources == nil || *v.Resources != (portal.EnvironmentResources{Cores: 2, MemoryMiB: 4096, DiskGiB: 40}) {
		t.Fatalf("%+v", v)
	}
	// The key exists already; how to use it is not said before the delivery.
	if a := v.Access; a.State != "Preparing" || a.Login != nil || a.KnownHosts != nil || deref(a.KeySource) != "generated" || !a.PrivateKeyStored || !strings.HasPrefix(deref(a.KeyFingerprint), "SHA256:") {
		t.Fatalf("%+v", a)
	}
	x.report(id, resources.TenantProvisioning, func(st *resources.TenantStatus) {
		st.Work.Software = []resources.SoftwareProgress{{Name: "nodejs", State: resources.SoftwareRunning}}
	})
	if v := x.see("a", id); v.State != "Preparing" || deref(v.Power) != "Running" || !slices.Equal(v.Software, []string{"nodejs"}) {
		t.Fatalf("%+v", v)
	}

	x.e.Advance(time.Minute)
	installed := func(st *resources.TenantStatus) {
		st.EverReady, st.EgressIP = true, "198.51.100.77"
		st.Work.Software = []resources.SoftwareProgress{{Name: "nodejs", State: resources.SoftwareDone}}
	}
	key := hostKey(t)
	x.report(id, resources.TenantReady, func(st *resources.TenantStatus) { installed(st); st.Work.SSHHostKeys = []string{key} })
	if v := x.see("a", id); v.State != "Ready" || v.Access.State != "Preparing" || v.Access.Login == nil {
		t.Fatalf("delivered, the account not there yet: %+v", v)
	}
	x.e.Deliver(host)
	x.account(id, resources.AccountActive, "")
	v = x.see("a", id)
	if v.State != "Ready" || deref(v.EgressIP) != "198.51.100.77" || !deref(v.DeliveredAt).Equal(x.e.Now().Truncate(time.Microsecond)) || v.DeleteAfter != nil {
		t.Fatalf("%+v", v)
	}
	if a := v.Access; a.State != "Connectable" || !strings.HasPrefix(deref(a.Login), "ssh -p ") || !strings.HasSuffix(deref(a.Login), " "+id+"@203.0.113.121") ||
		!strings.HasPrefix(deref(a.KnownHosts), "[203.0.113.121]:") {
		t.Fatalf("%+v", a)
	}

	// The machine was turned off from inside.
	x.report(id, resources.TenantReady, func(st *resources.TenantStatus) { installed(st); st.Work.Power = "stopped" })
	if v := x.see("a", id); deref(v.Power) != "Stopped" || v.Access.State != "Unavailable" || v.Access.Login == nil {
		t.Fatalf("%+v", v)
	}
	// Something is wrong; what, is not said.
	x.report(id, resources.TenantDegraded, func(st *resources.TenantStatus) {
		installed(st)
		st.Conditions = []resources.Condition{{Type: resources.CondGatewayHealthy, Class: resources.ClassHealth, Status: resources.CondFalse, Reason: markReason, ObservedGeneration: st.ObservedGeneration}}
	})
	x.account(id, resources.AccountFailed, "RelayUnreachable")
	if v := x.see("a", id); v.State != "Problem" || v.Access.State != "Unavailable" {
		t.Fatalf("%+v", v)
	}

	// The operator changes what the next work VM gets: this one still has
	// what it has.
	if err := x.e.DB.Tx(x.e.Ctx, func(tx pgx.Tx) error {
		tn := x.e.Tenant(id)
		return tenants.SetSoftware(x.e.Ctx, tx, &tn, []string{"other"})
	}); err != nil {
		t.Fatal(err)
	}
	if v := x.see("a", id); !slices.Equal(v.Software, []string{"nodejs"}) {
		t.Fatalf("software %v", v.Software)
	}
	x.report(id, resources.TenantReady, func(st *resources.TenantStatus) { st.EverReady = true })
	if v := x.see("a", id); v.Software == nil || len(v.Software) != 0 {
		t.Fatalf("software %v of a work VM without any", v.Software)
	}

	// Ports, with and without a domain for them.
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.PortSetting{{Port: 3000, Protocol: "http", Note: "my page"}}); err != nil {
		t.Fatal(err)
	}
	url := "https://" + strings.ToLower(id) + "3000." + ctltest.ServiceDomain
	if v := x.see("a", id); len(v.Services) != 1 || !reflect.DeepEqual(v.Services[0], portal.EnvironmentService{Port: 3000, Protocol: "http", Note: "my page", URL: &url}) || v.State != "Updating" {
		t.Fatalf("%+v", v)
	}
	x.e.Tenants.ServiceDomain = ""
	if v := x.see("a", id); len(v.Services) != 1 || v.Services[0].URL != nil {
		t.Fatalf("%+v", v.Services)
	}
	x.e.Tenants.ServiceDomain = ctltest.ServiceDomain

	// On its way out.
	if _, err := x.e.Tenants.Destroy(x.e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if v := x.see("a", id); v.State != "Closing" || !deref(v.DeleteAfter).Equal(x.e.Now().Add(time.Hour).Truncate(time.Microsecond)) || v.Access.State != "Unavailable" {
		t.Fatalf("%+v", v)
	}
	if v := x.see("a", id); v.CanManage || v.CanOpenPorts {
		t.Fatalf("%+v", v)
	}
}

// The list has the user's own, the oldest first.
func TestEnvironmentsOfUser(t *testing.T) {
	x := newEnv(t)
	x.e.AddProxies(10, 4)
	if l, err := x.s.Environments(x.e.Ctx, "a"); err != nil || len(l) != 0 {
		t.Fatalf("%v %v", l, err)
	}
	first := x.tenant("k1", "a")
	other := x.tenant("k2", "b")
	second := x.tenant("k3", "a")
	x.e.Exec(`UPDATE tenants SET created_at = now() - interval '1 hour' WHERE id = $1`, second)
	ids := func(user string) (out []string) {
		t.Helper()
		l, err := x.s.Environments(x.e.Ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range l {
			out = append(out, v.ID)
		}
		return out
	}
	if got := ids("a"); !slices.Equal(got, []string{second, first}) {
		t.Fatalf("%v, want %v", got, []string{second, first})
	}
	if got := ids("b"); !slices.Equal(got, []string{other}) {
		t.Fatal(got)
	}
	// Being handed over: neither of the two sees it.
	next := "b"
	if pending, err := x.e.Tenants.SetOwner(x.e.Ctx, first, &next); err != nil || !pending {
		t.Fatal(pending, err)
	}
	x.e.Exec(`UPDATE tenants SET phase = 'Deleted' WHERE id = $1`, second)
	if a, b := ids("a"), ids("b"); len(a) != 0 || !slices.Equal(b, []string{other}) {
		t.Fatalf("%v %v", a, b)
	}
}

// ---------- login keys ----------

func (x *env) by(user string) portal.KeyChange {
	return portal.KeyChange{UserID: user, Session: user + "-s", Audit: func(fp string) pg.Audit {
		b, _ := json.Marshal(map[string]string{"fingerprint": fp})
		return pg.Audit{Method: "POST", Path: "key", ResultStatus: 200, Actor: pg.Actor(user), RequestSummary: b}
	}}
}

// trace is everything a refused operation must leave alone.
func (x *env) trace(id string) string {
	x.t.Helper()
	var s string
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT concat_ws(' ', t.access_key, t.access_key_source, md5(t.access_key_priv_ct), (SELECT count(*) FROM audit_log),
		(SELECT max(generation) FROM resources WHERE kind = 'AccessPoint')) FROM tenants t WHERE id = $1`, id).Scan(&s); err != nil {
		x.t.Fatal(err)
	}
	return s
}

type keyOp struct {
	name string
	run  func(x *env, id string, by portal.KeyChange) error
}

var ownKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

var keyOps = []keyOp{
	{"set", func(x *env, id string, by portal.KeyChange) error {
		return x.s.SetLoginKey(x.e.Ctx, id, by, ownKey+" laptop")
	}},
	{"generate", func(x *env, id string, by portal.KeyChange) error { return x.s.GenerateLoginKey(x.e.Ctx, id, by) }},
	{"reveal", func(x *env, id string, by portal.KeyChange) error {
		k, err := x.s.PrivateKey(x.e.Ctx, id, by)
		if err != nil && (k.PEM != nil || k.Fingerprint != "") {
			return errors.New("a refusal gave a key")
		}
		return err
	}},
	{"forget", func(x *env, id string, by portal.KeyChange) error { return x.s.ForgetPrivateKey(x.e.Ctx, id, by) }},
	{"revoke", func(x *env, id string, by portal.KeyChange) error { return x.s.RevokeLoginKey(x.e.Ctx, id, by) }},
}

// The operations do what the admin's do, with one record each.
func TestLoginKeys(t *testing.T) {
	x := newEnv(t)
	x.e.AddProxies(10, 2)
	id := x.tenant("k1", "a")
	x.ready(id)
	a := x.by("a")
	records := func() int { return x.e.Count(`SELECT count(*) FROM audit_log WHERE path = 'key' AND actor = 'user:a'`) }
	access := func() portal.EnvironmentAccess { t.Helper(); return x.see("a", id).Access }
	account := func() string {
		t.Helper()
		ap := x.e.AccessPoint(host)
		acc, ok := tenants.Account(&ap, id)
		if !ok {
			return ""
		}
		return tenants.KeyFingerprint(acc.AuthorizedKeys[0])
	}

	k, err := x.s.PrivateKey(x.e.Ctx, id, a)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(k.PEM)
	if err != nil {
		t.Fatal(err)
	}
	first := access()
	if ssh.FingerprintSHA256(signer.PublicKey()) != k.Fingerprint || deref(first.KeyFingerprint) != k.Fingerprint || account() != k.Fingerprint || records() != 1 {
		t.Fatalf("%s, shown %+v, in the account %s, %d records", k.Fingerprint, first, account(), records())
	}

	if err := x.s.GenerateLoginKey(x.e.Ctx, id, a); err != nil {
		t.Fatal(err)
	}
	second := access()
	if deref(second.KeyFingerprint) == k.Fingerprint || deref(second.KeySource) != "generated" || !second.PrivateKeyStored || account() != deref(second.KeyFingerprint) || records() != 2 {
		t.Fatalf("%+v, in the account %s, %d records", second, account(), records())
	}
	if n := x.e.Count(`SELECT count(*) FROM audit_log WHERE path = 'key' AND request_summary->>'fingerprint' = $1`, deref(second.KeyFingerprint)); n != 1 {
		t.Errorf("%d records name the new key", n)
	}

	if err := x.s.ForgetPrivateKey(x.e.Ctx, id, a); err != nil {
		t.Fatal(err)
	}
	if v := access(); v.PrivateKeyStored || deref(v.KeyFingerprint) != deref(second.KeyFingerprint) || records() != 3 {
		t.Fatalf("%+v", v)
	}
	if _, err := x.s.PrivateKey(x.e.Ctx, id, a); !errors.Is(err, portal.ErrNoStoredKey) || records() != 3 {
		t.Fatalf("%v, %d records", err, records())
	}

	if err := x.s.SetLoginKey(x.e.Ctx, id, a, ownKey+" laptop"); err != nil {
		t.Fatal(err)
	}
	if v := access(); deref(v.KeyFingerprint) != tenants.KeyFingerprint(ownKey) || deref(v.KeySource) != "own" || v.PrivateKeyStored || account() != tenants.KeyFingerprint(ownKey) || records() != 4 {
		t.Fatalf("%+v", v)
	}
	before := x.trace(id)
	for _, bad := range []string{"", "x", "ssh-rsa AAAA", "command=\"x\" " + ownKey, ownKey + "\n" + ownKey} {
		err := x.s.SetLoginKey(x.e.Ctx, id, a, bad)
		if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeSchemaInvalidValue || re.Details["field"] != "publicKey" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if x.trace(id) != before {
		t.Error("a bad key changed something")
	}

	if err := x.s.RevokeLoginKey(x.e.Ctx, id, a); err != nil {
		t.Fatal(err)
	}
	if v := access(); v.KeyFingerprint != nil || v.KeySource != nil || v.State != "Unavailable" || account() != "" || records() != 5 {
		t.Fatalf("%+v, in the account %q", v, account())
	}
	// Nothing to revoke or to forget is no error (03 §4.12).
	for _, op := range keyOps[3:] {
		if err := op.run(x, id, a); err != nil {
			t.Errorf("%s with no key: %v", op.name, err)
		}
	}
}

// Whoever may not, gets nothing and leaves no trace, whatever the portal
// checked before (03 §4.12: the owner is looked at again).
func TestLoginKeyRefusals(t *testing.T) {
	x := newEnv(t)
	x.e.AddProxies(10, 2)
	id := x.tenant("k1", "a")
	x.ready(id)
	for _, c := range []struct {
		name     string
		user     string
		set, end string
		want     error
		// but are the operations the case does not stop.
		but []string
	}{
		{"someone else's", "b", ``, ``, pg.ErrNotFound, nil},
		{"nobody's", "a", `UPDATE tenants SET owner_user_id = NULL, ownership_state = 'Unassigned'`,
			`UPDATE tenants SET owner_user_id = 'a', ownership_state = 'Assigned'`, pg.ErrNotFound, nil},
		{"being handed over", "a", `UPDATE tenants SET ownership_state = 'Transferring'`, `UPDATE tenants SET ownership_state = 'Assigned'`, pg.ErrNotFound, nil},
		{"deleted", "a", `UPDATE tenants SET phase = 'Deleted'`, `UPDATE tenants SET phase = 'Ready'`, pg.ErrNotFound, nil},
		{"disabled user", "a", `UPDATE users SET disabled_at = now() WHERE id = 'a'`, `UPDATE users SET disabled_at = NULL`, pg.ErrUserDisabled, nil},
		{"session revoked", "a", `UPDATE user_sessions SET revoked_at = now() WHERE id = 'a-s'`, `UPDATE user_sessions SET revoked_at = NULL`, pg.ErrSessionEnded, nil},
		{"host not to be written to", "a", `UPDATE agents SET write_blocked_reason = '` + markReason + `'`, `UPDATE agents SET write_blocked_reason = NULL`, portal.ErrNotAvailable, []string{"reveal"}},
		{"going to be deleted", "a", `UPDATE tenants SET phase = 'PendingDeletion'`, `UPDATE tenants SET phase = 'Ready'`, portal.ErrNotAvailable, []string{"reveal", "forget", "revoke"}},
	} {
		if c.set != "" {
			x.e.Exec(c.set)
		}
		for _, op := range keyOps {
			if slices.Contains(c.but, op.name) {
				continue
			}
			before := x.trace(id)
			if err := op.run(x, id, x.by(c.user)); !errors.Is(err, c.want) || strings.Contains(err.Error(), markReason) {
				t.Errorf("%s, %s: %v, want %v", c.name, op.name, err, c.want)
			}
			if after := x.trace(id); after != before {
				t.Errorf("%s, %s: %s became %s", c.name, op.name, before, after)
			}
		}
		if c.want == pg.ErrNotFound {
			if _, err := x.s.Environment(x.e.Ctx, c.user, id); !errors.Is(err, pg.ErrNotFound) {
				t.Errorf("%s: read with %v", c.name, err)
			}
		}
		if c.end != "" {
			x.e.Exec(c.end)
		}
	}
	for _, op := range keyOps {
		if err := op.run(x, "nothere", x.by("a")); !errors.Is(err, pg.ErrNotFound) {
			t.Errorf("%s of nothing: %v", op.name, err)
		}
	}

	// No record, no key and no change: the record is part of it.
	broken := x.by("a")
	broken.Audit = func(string) pg.Audit { return pg.Audit{Method: "POST", Path: "key", RequestSummary: []byte("{")} }
	for _, op := range keyOps {
		before := x.trace(id)
		if err := op.run(x, id, broken); err == nil {
			t.Errorf("%s went through without a record", op.name)
		}
		if after := x.trace(id); after != before {
			t.Errorf("%s without a record: %s became %s", op.name, before, after)
		}
	}
}

// ---------- the Meridian ----------

// withMeridian makes a delivered tenant of user a whose Meridian is a
// server on this computer.
func (x *env) withMeridian(answer http.HandlerFunc) (id string, port int) {
	x.t.Helper()
	srv := httptest.NewServer(answer)
	x.t.Cleanup(srv.Close)
	port = srv.Listener.Addr().(*net.TCPAddr).Port
	x.e.AddProxies(10, 2)
	id = x.tenant("k1", "a")
	x.ready(id)
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.PortSetting{{Port: port, Protocol: "http", Meridian: ptr(true)}}); err != nil {
		x.t.Fatal(err)
	}
	x.e.Exec(`UPDATE resources SET spec = jsonb_set(spec, '{gateway,egressAddress}', '"127.0.0.1/8"') WHERE kind = 'Tenant'`)
	if err := x.e.Routes.Reload(x.e.Ctx); err != nil {
		x.t.Fatal(err)
	}
	return id, port
}

// The state of the entrance as its owner sees it (03 §4.12).
func TestMeridianStates(t *testing.T) {
	x := newEnv(t)
	x.e.AddProxies(10, 2)
	id := x.tenant("k1", "a")
	x.ready(id)
	set := func(list ...tenants.PortSetting) {
		t.Helper()
		if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, list); err != nil {
			t.Fatal(err)
		}
	}
	name := "https://" + core.IDKey(id) + "3456." + ctltest.ServiceDomain
	want := func(what, state, base string) {
		t.Helper()
		m, err := x.s.Meridian(x.e.Ctx, "a", id)
		if err != nil || m.State != state || deref(m.BaseURL) != base || m.MaxKeys != 10 {
			t.Fatalf("%s: %+v %s %v", what, m, deref(m.BaseURL), err)
		}
	}
	live := func() {
		t.Helper()
		x.report(id, resources.TenantReady, func(st *resources.TenantStatus) {
			st.EverReady = true
			for _, c := range []string{resources.CondGatewayFirewalled, resources.CondGatewayConfigured} {
				st.Conditions = append(st.Conditions, resources.Condition{Type: c, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: st.ObservedGeneration})
			}
		})
	}
	web, mer := tenants.PortSetting{Port: 3000, Protocol: "http"}, tenants.PortSetting{Port: 3456, Protocol: "http", Meridian: ptr(true)}
	want("no port", "NotSet", "")
	set(web)
	want("an ordinary port", "NotSet", "")
	set(web, mer)
	want("just opened", "Preparing", name)
	live()
	want("open", "Ready", name)
	if v := x.see("a", id); v.Services[0].Meridian || !v.Services[1].Meridian || !v.Services[0].Live || !v.Services[1].Live {
		t.Errorf("%+v", v.Services)
	}
	if err := x.e.Tenants.FreezeMeridian(x.e.Ctx, id, true); err != nil {
		t.Fatal(err)
	}
	want("stopped by the operator", "Closed", "")
	if v := x.see("a", id); !v.Services[0].Live || v.Services[1].Live {
		t.Errorf("%+v", v.Services)
	}
	if err := x.e.Tenants.FreezeMeridian(x.e.Ctx, id, false); err != nil {
		t.Fatal(err)
	}
	x.e.Tenants.ServiceDomain = ""
	want("services are off", "Closed", "")
	x.e.Tenants.ServiceDomain = ctltest.ServiceDomain
	x.e.Exec(`UPDATE tenants SET phase = 'PendingDeletion'`)
	want("going to be deleted", "Closed", "")
	x.e.Exec(`UPDATE tenants SET phase = 'Ready'`)
	want("open again", "Ready", name)
	// After a restore from before the mark: which port it is, nobody knows.
	set(web)
	x.e.Exec(pg.HoldServicePorts)
	want("not looked at since a restore", "Closed", "")
	if v := x.see("a", id); v.Services[0].Live {
		t.Errorf("%+v", v.Services)
	}
	if _, err := x.s.Meridian(x.e.Ctx, "b", id); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestSubscriptions(t *testing.T) {
	x := newEnv(t)
	var asked atomic.Int32
	id, _ := x.withMeridian(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.URL.Path {
		case "/profiles/list":
			fmt.Fprint(w, `{"profiles":[{"id":"main","type":"claude-max","loggedIn":true,"email":"someone@`+`mail.example","planLabel":"Max 20x"}],"activeProfile":"main"}`)
		case "/v1/usage/quota/all":
			fmt.Fprintf(w, `{"profiles":[{"id":"main","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.5,"resetsAt":%d}]}]}`, time.Now().UnixMilli(), time.Now().Add(time.Hour).UnixMilli())
		default:
			t.Errorf("asked for %s", r.URL)
		}
	})
	v, err := x.s.Subscriptions(x.e.Ctx, "a", id)
	if err != nil || len(v.Items) != 1 || time.Since(v.ObservedAt) > time.Minute {
		t.Fatalf("%v %+v", err, v)
	}
	if i := v.Items[0]; i.Name != "main" || !i.Current || !i.Connected || deref(i.Plan) != "Max 20x" || deref(i.Account) != "s***@mail.example" ||
		i.FiveHour == nil || deref(i.FiveHour.Utilization) != 0.5 || i.FiveHour.ResetsAt == nil || i.SevenDay != nil {
		t.Fatalf("%+v", i)
	}
	if _, err := x.s.Subscriptions(x.e.Ctx, "a", id); err != nil || asked.Load() != 2 {
		t.Fatalf("%v, %d questions", err, asked.Load())
	}
	if _, err := x.s.Subscriptions(x.e.Ctx, "b", id); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("someone else's: %v", err)
	}
	// A closed entrance is not asked, although the last answer is fresh.
	if err := x.e.Tenants.FreezeMeridian(x.e.Ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := x.s.Subscriptions(x.e.Ctx, "a", id); !errors.Is(err, portal.ErrMeridianUnavailable) || asked.Load() != 2 {
		t.Fatalf("closed: %v, %d questions", err, asked.Load())
	}
}

// A Meridian that says nothing sensible is unavailable, not empty.
func TestSubscriptionsUnavailable(t *testing.T) {
	x := newEnv(t)
	id, _ := x.withMeridian(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusInternalServerError) })
	if _, err := x.s.Subscriptions(x.e.Ctx, "a", id); !errors.Is(err, portal.ErrMeridianUnavailable) {
		t.Fatal(err)
	}
}

func TestAPIKeys(t *testing.T) {
	x := newEnv(t)
	id, port := x.withMeridian(func(http.ResponseWriter, *http.Request) {})
	a := x.by("a")
	fits := func(value string) bool { _, ok := x.e.Routes.KeyFits(core.IDKey(id), port, value); return ok }
	records := func(key string) int {
		return x.e.Count(`SELECT count(*) FROM audit_log WHERE path = 'key' AND request_summary->>'fingerprint' = $1`, key)
	}

	k, value, err := x.s.CreateAPIKey(x.e.Ctx, id, a, " laptop ")
	if err != nil || k.Name != "laptop" || !strings.HasSuffix(value, k.Suffix) || !fits(value) || records(k.ID) != 1 {
		t.Fatalf("%v %+v", err, k)
	}
	list, err := x.s.APIKeys(x.e.Ctx, "a", id)
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], k) {
		t.Fatalf("%v %+v, made %+v", err, list, k)
	}
	if shown, v, err := x.s.RevealAPIKey(x.e.Ctx, id, a, k.ID); err != nil || v != value || shown.ID != k.ID || records(k.ID) != 2 {
		t.Fatal(err)
	}
	r, second, err := x.s.RotateAPIKey(x.e.Ctx, id, a, k.ID)
	if err != nil || second == value || fits(value) || !fits(second) || r.RotatedAt == nil || records(k.ID) != 3 {
		t.Fatalf("%v %+v", err, r)
	}
	for _, name := range []string{"", "a\nb"} {
		if _, _, err := x.s.CreateAPIKey(x.e.Ctx, id, a, name); err == nil {
			t.Fatal("a bad name")
		} else if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeSchemaInvalidValue || re.Details["field"] != "name" {
			t.Fatal(err)
		}
	}
	for range tenants.MaxMeridianKeys - 1 {
		if _, _, err := x.s.CreateAPIKey(x.e.Ctx, id, a, "k"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := x.s.CreateAPIKey(x.e.Ctx, id, a, "one more"); !errors.Is(err, portal.ErrKeyLimit) {
		t.Fatal(err)
	}

	// The host has no part in it.
	x.e.Exec(`UPDATE agents SET write_blocked_reason = '` + markReason + `'`)
	if err := x.s.DeleteAPIKey(x.e.Ctx, id, a, list[0].ID); err != nil || fits(second) || records(k.ID) != 4 {
		t.Fatal(err)
	}
	k, value, err = x.s.CreateAPIKey(x.e.Ctx, id, a, "after")
	if err != nil {
		t.Fatal(err)
	}

	ops := map[string]func(by portal.KeyChange) error{
		"create": func(by portal.KeyChange) error {
			_, v, err := x.s.CreateAPIKey(x.e.Ctx, id, by, "x")
			return none(v, err)
		},
		"rotate": func(by portal.KeyChange) error {
			_, v, err := x.s.RotateAPIKey(x.e.Ctx, id, by, k.ID)
			return none(v, err)
		},
		"reveal": func(by portal.KeyChange) error {
			_, v, err := x.s.RevealAPIKey(x.e.Ctx, id, by, k.ID)
			return none(v, err)
		},
		"delete": func(by portal.KeyChange) error { return x.s.DeleteAPIKey(x.e.Ctx, id, by, k.ID) },
	}
	all := []string{"create", "rotate", "reveal", "delete"}
	for _, c := range []struct {
		name, user, set, end string
		want                 error
		ops                  []string
	}{
		{"someone else's", "b", ``, ``, pg.ErrNotFound, all},
		{"being handed over", "a", `UPDATE tenants SET ownership_state = 'Transferring'`, `UPDATE tenants SET ownership_state = 'Assigned'`, pg.ErrNotFound, all},
		{"disabled user", "a", `UPDATE users SET disabled_at = now() WHERE id = 'a'`, `UPDATE users SET disabled_at = NULL`, pg.ErrUserDisabled, all},
		{"session revoked", "a", `UPDATE user_sessions SET revoked_at = now() WHERE id = 'a-s'`, `UPDATE user_sessions SET revoked_at = NULL`, pg.ErrSessionEnded, all},
		{"going to be deleted", "a", `UPDATE tenants SET phase = 'PendingDeletion'`, `UPDATE tenants SET phase = 'Ready'`, portal.ErrNotAvailable, []string{"create", "rotate"}},
	} {
		if c.set != "" {
			x.e.Exec(c.set)
		}
		before := x.e.Count(`SELECT count(*) FROM audit_log`)
		for _, op := range c.ops {
			if err := ops[op](x.by(c.user)); !errors.Is(err, c.want) {
				t.Errorf("%s, %s: %v, want %v", c.name, op, err, c.want)
			}
		}
		if n := x.e.Count(`SELECT count(*) FROM audit_log`); n != before || !fits(value) {
			t.Errorf("%s: %d records", c.name, n-before)
		}
		if c.want == pg.ErrNotFound {
			if l, err := x.s.APIKeys(x.e.Ctx, c.user, id); !errors.Is(err, pg.ErrNotFound) || l != nil {
				t.Errorf("%s: the list is %v %v", c.name, l, err)
			}
		}
		if c.end != "" {
			x.e.Exec(c.end)
		}
	}
	if err := ops["delete"](a); err != nil {
		t.Fatal(err)
	}
	if err := ops["reveal"](a); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
}

// none makes an error of a refusal that came with a value.
func none(value string, err error) error {
	if err != nil && value != "" {
		return errors.New("a refusal gave a key")
	}
	return err
}
