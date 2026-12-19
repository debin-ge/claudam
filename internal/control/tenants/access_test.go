package tenants_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// Keys are generated per test run; none is committed.

func authorizedLine(t *testing.T, pub any) string {
	t.Helper()
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func ed25519Line(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return authorizedLine(t, pub)
}

func ecdsaLine(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return authorizedLine(t, &k.PublicKey)
}

func TestParseAccessKey(t *testing.T) {
	ed := ed25519Line(t)
	ec := ecdsaLine(t)
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rs := authorizedLine(t, &rk.PublicKey)
	edBlob := strings.Fields(ed)[1]
	cases := []struct {
		name, in string
		ok       bool
		line     string
		comment  string
		hint     bool
	}{
		{name: "ed25519 with comment", in: ed + " alice@laptop", ok: true, line: ed, comment: "alice@laptop"},
		{name: "no comment", in: ed, ok: true, line: ed},
		{name: "surrounding space", in: "  " + ed + "\t a b  \n", ok: true, line: ed, comment: "a b"},
		{name: "tab separated", in: strings.Replace(ed, " ", "\t", 1), ok: true, line: ed},
		{name: "ecdsa", in: ec + " x", ok: true, line: ec, comment: "x"},
		{name: "100 wide characters", in: ed + " " + strings.Repeat("中", 100), ok: true, line: ed, comment: strings.Repeat("中", 100)},
		{name: "101 characters", in: ed + " " + strings.Repeat("a", 101)},
		{name: "control character", in: ed + " a\x07b"},
		{name: "invalid utf-8", in: ed + " a\xffb"},
		{name: "two lines", in: ed + "\n" + ed},
		{name: "carriage return", in: ed + " a\rb"},
		{name: "options", in: `from="10.0.0.1" ` + ed},
		{name: "options without quotes", in: "no-pty " + ed},
		{name: "rsa", in: rs, hint: true},
		{name: "unknown type", in: "ssh-dss " + edBlob, hint: true},
		{name: "blob of another type", in: "ecdsa-sha2-nistp256 " + edBlob},
		{name: "not base64", in: "ssh-ed25519 !!!!"},
		{name: "type only", in: "ssh-ed25519"},
		{name: "empty", in: "   "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, err := tenants.ParseAccessKey(c.in)
			if !c.ok {
				var re *resources.Error
				if !errors.As(err, &re) || re.Code != resources.CodeSchemaInvalidValue || re.Details["field"] != "publicKey" {
					t.Fatalf("got %#v %v", k, err)
				}
				if c.hint && re.Details["hint"] == nil {
					t.Fatalf("no hint: %v", re)
				}
				// The error never quotes the key.
				for _, blob := range []string{edBlob, strings.Fields(rs)[1]} {
					if strings.Contains(err.Error(), blob) || strings.Contains(err.Error(), blob[:24]) {
						t.Fatalf("error quotes the key: %v", err)
					}
				}
				return
			}
			if err != nil || k.Line != c.line || k.Comment != c.comment || k.Type != strings.Fields(c.line)[0] {
				t.Fatalf("got %+v %v", k, err)
			}
		})
	}
	// The fingerprint is OpenSSH's SHA256 one.
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ed))
	if err != nil {
		t.Fatal(err)
	}
	if got := tenants.KeyFingerprint(ed); got != ssh.FingerprintSHA256(pk) {
		t.Fatalf("fingerprint %s want %s", got, ssh.FingerprintSHA256(pk))
	}
}

// Both per-tenant private keys pass the agent's check (01 §8.2) and the
// public line matches the private key.
func TestGeneratedKeys(t *testing.T) {
	for name, gen := range map[string]func(string) (tenants.PlatformKey, error){
		"platform": tenants.NewPlatformKey, "access host": tenants.NewAccessHostKey,
	} {
		k, err := gen("cc0001")
		if err != nil {
			t.Fatal(name, err)
		}
		if err := resources.CheckSSHPrivateKey(string(k.PrivatePEM)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		signer, err := ssh.ParsePrivateKey(k.PrivatePEM)
		if err != nil {
			t.Fatal(name, err)
		}
		pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		if !strings.HasPrefix(k.PublicLine, pub+" ") || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
			t.Fatalf("%s: public %q does not match", name, k.PublicLine)
		}
	}
	k, _ := tenants.NewAccessHostKey("cc0007")
	if !strings.HasSuffix(k.PublicLine, " claudam-ap:cc0007") {
		t.Fatalf("comment %q", k.PublicLine)
	}
}

const apHost = "metal-a"

// withAP declares an Access template and the host's access point.
func withAP(t *testing.T, e *ctltest.Env) tenants.AccessPoint {
	t.Helper()
	return e.CreateAccessPoint(apHost, 1)
}

// hostKeys reports the tenant Ready with a fresh work VM host key for its
// declared incarnation and returns that key.
func hostKeys(t *testing.T, e *ctltest.Env, id string) string {
	t.Helper()
	hk := ed25519Line(t)
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, WorkHostKeys: []string{ecdsaLine(t), hk}})
	return hk
}

func setKey(t *testing.T, e *ctltest.Env, id, line string) {
	t.Helper()
	k, err := tenants.ParseAccessKey(line)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.SetAccessKey(e.Ctx, id, k); err != nil {
		t.Fatal(err)
	}
}

// dropKey revokes the key the scheduler generated (08 rule 5.18), for
// tests that start from a tenant without a key.
func dropKey(t *testing.T, e *ctltest.Env, id string) {
	t.Helper()
	if err := e.Tenants.ClearAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
}

func accountIDs(ap tenants.AccessPoint) []string {
	out := []string{}
	for _, a := range ap.Spec.Accounts {
		out = append(out, a.Tenant)
	}
	return out
}

func view(t *testing.T, e *ctltest.Env, id string) tenants.AccessView {
	t.Helper()
	v, err := tenants.View(e.Ctx, e.DB.Pool, e.Vault, e.Tenant(id), "203.0.113.121", resources.RevisionAccessPoint)
	if err != nil {
		t.Fatal(err)
	}
	listState(t, e, id, resources.RevisionAccessPoint, v.State)
	return v
}

// listState checks the tenant list's accessState against the view's
// state (03 §4.9: the list shows access.state of the detail).
func listState(t *testing.T, e *ctltest.Env, id string, rev int, want string) {
	t.Helper()
	states, err := tenants.AccessStates(e.Ctx, e.DB.Pool, []tenants.Tenant{e.Tenant(id)}, func(string) int { return rev })
	if err != nil || states[id] != want {
		t.Fatalf("list accessState %q, view %q (%v)", states[id], want, err)
	}
}

func wantView(t *testing.T, e *ctltest.Env, id, state, reason string) tenants.AccessView {
	t.Helper()
	v := view(t, e, id)
	if v.State != state || v.Reason != reason {
		t.Fatalf("access of %s: %s/%s, want %s/%s", id, v.State, v.Reason, state, reason)
	}
	return v
}

func secretVersions(t *testing.T, e *ctltest.Env, name string) (live []int64, purged int) {
	t.Helper()
	rows, err := e.DB.Pool.Query(e.Ctx, `SELECT version, purged_at IS NOT NULL, type FROM secrets WHERE host = $1 AND name = $2 ORDER BY version`, apHost, name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	live = []int64{}
	for rows.Next() {
		var v int64
		var p bool
		var typ string
		if err := rows.Scan(&v, &p, &typ); err != nil {
			t.Fatal(err)
		}
		if typ != resources.SecretSSHPrivateKey {
			t.Fatalf("%s v%d is %s", name, v, typ)
		}
		if p {
			purged++
		} else {
			live = append(live, v)
		}
	}
	return live, purged
}

// The whole way of one account: a key alone waits for the work VM host
// key; Ready with the key adds the account and both key secrets; a work VM
// rebuild drops it until the new host key; a pending deletion drops it and
// undelete brings it back; revoking the key drops it.
func TestAccountLifecycle(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	ap := withAP(t, e)
	if len(ap.Spec.Accounts) != 0 || ap.Name != "ap-1" || ap.Spec.VMID != core.PlatformVMID(1) || ap.MinSchemaRevision != resources.RevisionAccessPoint {
		t.Fatalf("access point %+v", ap)
	}
	dropKey(t, e, id)
	wantView(t, e, id, tenants.AccessNoKey, "")

	key := ed25519Line(t)
	setKey(t, e, id, key+" alice")
	v := wantView(t, e, id, resources.AccountInactive, tenants.AccessWaitingForHostKey)
	if v.Key == nil || v.Key.Comment != "alice" || v.Key.Type != "ssh-ed25519" || v.Key.Fingerprint != tenants.KeyFingerprint(key) || v.Key.SetAt.IsZero() {
		t.Fatalf("key view %+v", v.Key)
	}
	slot := *e.Tenant(id).Slot
	port := core.AccessPort(core.AccessBasePortDefault, slot)
	if v.Port == nil || *v.Port != port || *v.Login != "ssh -p "+strconv.Itoa(port)+" "+id+"@203.0.113.121" {
		t.Fatalf("endpoint %+v", v)
	}
	hostPub, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id)
	if err != nil || !strings.HasPrefix(hostPub, "ssh-ed25519 ") {
		t.Fatalf("access host key %q %v", hostPub, err)
	}
	if *v.KnownHosts != "[203.0.113.121]:"+strconv.Itoa(port)+" "+hostPub {
		t.Fatalf("knownHosts %q", *v.KnownHosts)
	}
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 0 {
		t.Fatalf("accounts before the host key: %v", got)
	}

	gen := e.AccessPoint(apHost).Generation
	hk := hostKeys(t, e, id)
	ap = e.AccessPoint(apHost)
	if ap.Generation != gen+1 || len(ap.Spec.Accounts) != 1 {
		t.Fatalf("after host key: gen %d→%d accounts %v", gen, ap.Generation, accountIDs(ap))
	}
	a := ap.Spec.Accounts[0]
	inc := e.Spec(id).Work.Incarnation
	want := resources.AccessAccount{Tenant: id, WorkIncarnation: inc, WorkHostKey: hk, AuthorizedKeys: []string{key},
		PlatformKey: resources.SecretRef{Name: core.PlatformKeySecretName(id), Version: 1},
		HostKey:     resources.SecretRef{Name: core.AccessHostKeySecretName(id), Version: 1}}
	if !equalAccount(a, want) {
		t.Fatalf("account %+v\nwant %+v", a, want)
	}
	for _, n := range []string{core.PlatformKeySecretName(id), core.AccessHostKeySecretName(id)} {
		if live, _ := secretVersions(t, e, n); len(live) != 1 || live[0] != 1 {
			t.Fatalf("secret %s versions %v", n, live)
		}
	}
	wantView(t, e, id, resources.AccountPending, "")

	// The agent reports the account Active; the external check result
	// shows in the view.
	e.Deliver(apHost)
	e.ReportAccessPoint(apHost, resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: resources.TenantReady},
		Accounts: []resources.AccessAccountState{{Tenant: id, State: resources.AccountActive}}})
	wantView(t, e, id, resources.AccountActive, "")
	at := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET ap_external_check = $2 WHERE name = $1`, apHost,
		`{"at":"`+at.Format(time.RFC3339)+`","accounts":{"`+id+`":"Pass"}}`); err != nil {
		t.Fatal(err)
	}
	if v := view(t, e, id); v.ExternalCheck == nil || v.ExternalCheck.Result != "Pass" || !v.ExternalCheck.At.Equal(at) {
		t.Fatalf("external check %+v", v.ExternalCheck)
	}
	// An agent that cannot take the access point leaves it Pending.
	if v, _ := tenants.View(e.Ctx, e.DB.Pool, e.Vault, e.Tenant(id), "203.0.113.121", resources.RevisionBase); v.State != resources.AccountPending || v.Reason != tenants.AccessAgentTooOld {
		t.Fatalf("old agent view %+v", v)
	}
	listState(t, e, id, resources.RevisionBase, resources.AccountPending)

	// Rebuilding the work VM drops the account until the new host key.
	if _, err := e.Tenants.ResetWork(e.Ctx, id, "", nil); err != nil {
		t.Fatal(err)
	}
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 0 {
		t.Fatalf("accounts after reset: %v", got)
	}
	wantView(t, e, id, resources.AccountInactive, tenants.AccessWaitingForHostKey)
	e.Deliver(apHost)
	// A host key of the old incarnation is not taken.
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, WorkHostKeys: []string{ed25519Line(t)}, WorkIncarnation: inc})
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 0 {
		t.Fatalf("old incarnation's key taken: %v", got)
	}
	hk2 := hostKeys(t, e, id)
	ap = e.AccessPoint(apHost)
	if len(ap.Spec.Accounts) != 1 || ap.Spec.Accounts[0].WorkHostKey != hk2 || ap.Spec.Accounts[0].WorkIncarnation != inc+1 ||
		ap.Spec.Accounts[0].PlatformKey.Version != 1 || ap.Spec.Accounts[0].HostKey.Version != 1 {
		t.Fatalf("after rebuild %+v", ap.Spec.Accounts)
	}
	// The same host key again changes nothing.
	gen = ap.Generation
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, WorkHostKeys: []string{hk2}})
	if e.AccessPoint(apHost).Generation != gen {
		t.Fatal("same host key raised the generation")
	}

	// A pending deletion drops the account; undelete brings it back.
	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 0 {
		t.Fatalf("accounts while deletion pending: %v", got)
	}
	wantView(t, e, id, resources.AccountInactive, tenants.AccessPendingDeletion)
	if _, err := tenants.ParseAccessKey(key); err != nil {
		t.Fatal(err)
	}
	k, _ := tenants.ParseAccessKey(ed25519Line(t))
	if err := e.Tenants.SetAccessKey(e.Ctx, id, k); !isCode(err, resources.CodeConflict) {
		t.Fatalf("key change while deletion pending: %v", err)
	}
	if _, err := e.Tenants.Undelete(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 1 {
		t.Fatalf("accounts after undelete: %v", got)
	}

	// The same key with another comment changes only the comment.
	gen = e.AccessPoint(apHost).Generation
	setKey(t, e, id, key+" laptop")
	if e.AccessPoint(apHost).Generation != gen || view(t, e, id).Key.Comment != "laptop" {
		t.Fatal("comment change touched the access point")
	}

	// Revoking drops the account; revoking again is fine.
	for range 2 {
		if err := e.Tenants.ClearAccessKey(e.Ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 0 {
		t.Fatalf("accounts after revoke: %v", got)
	}
	wantView(t, e, id, tenants.AccessNoKey, "")
}

func equalAccount(a, b resources.AccessAccount) bool {
	return a.Tenant == b.Tenant && a.WorkIncarnation == b.WorkIncarnation && a.WorkHostKey == b.WorkHostKey &&
		strings.Join(a.AuthorizedKeys, "\n") == strings.Join(b.AuthorizedKeys, "\n") && a.PlatformKey == b.PlatformKey && a.HostKey == b.HostKey
}

func isCode(err error, code string) bool {
	var re *resources.Error
	return errors.As(err, &re) && re.Code == code
}

var errRollback = errors.New("rollback")

// Each rule of 03 §3.2a keeps a tenant out of the account list on its
// own.
func TestAccountEligibility(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	withAP(t, e)
	setKey(t, e, id, ed25519Line(t))
	hostKeys(t, e, id)
	if got := accountIDs(e.AccessPoint(apHost)); len(got) != 1 {
		t.Fatalf("eligible tenant has no account: %v", got)
	}
	rules := map[string]string{
		"not ever ready":           `UPDATE tenants SET ever_ready = false WHERE id = $1`,
		"pending deletion":         `UPDATE tenants SET phase = 'PendingDeletion' WHERE id = $1`,
		"purged":                   `UPDATE tenants SET purged_at = now() WHERE id = $1`,
		"no key":                   `UPDATE tenants SET access_key = NULL WHERE id = $1`,
		"no platform key":          `UPDATE tenants SET platform_key_ct = NULL WHERE id = $1`,
		"no host key":              `UPDATE tenants SET work_host_key = NULL WHERE id = $1`,
		"host key of another work": `UPDATE tenants SET work_host_key_inc = work_host_key_inc - 1 WHERE id = $1`,
		"spec absent":              `UPDATE resources SET spec = jsonb_set(spec, '{state}', '"Absent"') WHERE kind = 'Tenant' AND name = $1`,
		"control":                  `SELECT $1::text`, // changes nothing
	}
	for name, stmt := range rules {
		t.Run(name, func(t *testing.T) {
			var accts []resources.AccessAccount
			err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(e.Ctx, stmt, id); err != nil {
					return err
				}
				var err error
				accts, err = tenants.Accounts(e.Ctx, tx, e.Vault, apHost)
				if err != nil {
					return err
				}
				return errRollback
			})
			if !errors.Is(err, errRollback) {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1, false: 0}[name == "control"]; len(accts) != want {
				t.Fatalf("%d accounts, want %d", len(accts), want)
			}
		})
	}
}

// Several tenants registering at the same time each end up in the list,
// sorted by id (the per-host lock of 03 §3.2a).
func TestConcurrentRegistration(t *testing.T) {
	e := setup(t)
	ids := readyN(t, e, 4)
	for _, id := range ids {
		hostKeys(t, e, id)
	}
	withAP(t, e)
	keys := map[string]tenants.AccessKey{}
	for _, id := range ids {
		keys[id], _ = tenants.ParseAccessKey(ed25519Line(t))
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(ids))
	for _, id := range ids {
		wg.Go(func() { errs <- e.Tenants.SetAccessKey(e.Ctx, id, keys[id]) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := accountIDs(e.AccessPoint(apHost))
	want := append([]string(nil), ids...)
	slices.Sort(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("accounts %v, want %v", got, want)
	}
	for _, a := range e.AccessPoint(apHost).Spec.Accounts {
		if a.AuthorizedKeys[0] != keys[a.Tenant].Line {
			t.Fatalf("%s has another tenant's key", a.Tenant)
		}
	}
}

// readyN provisions n tenants in one request and walks them to Ready.
func readyN(t *testing.T, e *ctltest.Env, n int) []string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-n-" + t.Name(), Count: n})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	e.Deliver(apHost)
	ids := []string{}
	for _, tn := range r.Tenants {
		ep := e.Proxy(*e.Tenant(tn.ID).ProxyID).Endpoint()
		e.ReportTenant(tn.ID, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
			ProxyVerified: ctltest.ProxyCond(true, "Pass", ep, "1.2.3.240")})
		e.WantPhase(tn.ID, tenants.Ready, "")
		ids = append(ids, tn.ID)
	}
	return ids
}

// A version is reused while it lives; once purged it is never revived and
// the account gets the next one.
func TestKeySecretVersions(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	withAP(t, e)
	key := ed25519Line(t)
	setKey(t, e, id, key)
	hostKeys(t, e, id)
	if err := e.Tenants.ClearAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	// The sync purges what nothing references any more.
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE secrets SET purged_at = now() WHERE host = $1 AND name = ANY($2)`, apHost,
		[]string{core.PlatformKeySecretName(id), core.AccessHostKeySecretName(id)}); err != nil {
		t.Fatal(err)
	}
	setKey(t, e, id, key)
	a := e.AccessPoint(apHost).Spec.Accounts
	if len(a) != 1 || a[0].PlatformKey.Version != 2 || a[0].HostKey.Version != 2 {
		t.Fatalf("accounts %+v", a)
	}
	for _, n := range []string{core.PlatformKeySecretName(id), core.AccessHostKeySecretName(id)} {
		if live, purged := secretVersions(t, e, n); len(live) != 1 || live[0] != 2 || purged != 1 {
			t.Fatalf("%s live %v purged %d", n, live, purged)
		}
	}
	// The new version holds the same key as the old one.
	pub, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id)
	if err != nil || pub == "" {
		t.Fatal(pub, err)
	}
}

// A tenant scheduled before access points has no access point host key:
// registering a key generates it; a new tenant gets one at scheduling.
func TestAccessHostKeyBackfill(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	var has bool
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT ap_host_key_ct IS NOT NULL FROM tenants WHERE id = $1`, id).Scan(&has); err != nil || !has {
		t.Fatalf("scheduler did not generate the access host key: %v", err)
	}
	dropKey(t, e, id) // such tenants had no key either
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET ap_host_key_ct = NULL, ap_host_key_nonce = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	withAP(t, e)
	hostKeys(t, e, id)
	if pub, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id); err != nil || pub != "" {
		t.Fatalf("%q %v", pub, err)
	}
	setKey(t, e, id, ed25519Line(t))
	pub, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id)
	if err != nil || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatalf("%q %v", pub, err)
	}
	if len(e.AccessPoint(apHost).Spec.Accounts) != 1 {
		t.Fatal("no account after backfill")
	}
}

// The access point host public key is stored with the private key; the
// view reads the column, and rows from before it get it at startup
// (05 §2.3, migration 10).
func TestAccessHostPublicKeyColumn(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	var stored *string
	read := func() {
		t.Helper()
		if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT ap_host_pub FROM tenants WHERE id = $1`, id).Scan(&stored); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if stored == nil || !strings.HasPrefix(*stored, "ssh-ed25519 ") || strings.Count(*stored, " ") != 1 {
		t.Fatalf("stored %v", stored)
	}
	want := *stored
	// Without the column the key comes from the sealed private key, the
	// same line.
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET ap_host_pub = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if pub, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id); err != nil || pub != want {
		t.Fatalf("derived %q %v", pub, err)
	}
	n, err := tenants.BackfillAccessHostPublicKeys(e.Ctx, e.DB, e.Vault)
	if err != nil || n != 1 {
		t.Fatalf("backfill %d %v", n, err)
	}
	read()
	if stored == nil || *stored != want {
		t.Fatalf("backfilled %v", stored)
	}
	if n, err := tenants.BackfillAccessHostPublicKeys(e.Ctx, e.DB, e.Vault); err != nil || n != 0 {
		t.Fatalf("second backfill %d %v", n, err)
	}
	// The view reads the column: a different value there shows.
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET ap_host_pub = 'ssh-ed25519 AAAAcolumn' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if pub, _ := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id); pub != "ssh-ed25519 AAAAcolumn" {
		t.Fatalf("not read from the column: %q", pub)
	}
}

// A key on a tenant not on a host yet is kept; the account follows once
// it is Ready with a host key.
func TestKeyBeforeScheduling(t *testing.T) {
	e := setup(t)
	withAP(t, e)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-first", Count: 1})
	if err != nil || len(r.Tenants) != 1 {
		t.Fatal(err, r)
	}
	id := r.Tenants[0].ID
	setKey(t, e, id, ed25519Line(t))
	wantView(t, e, id, resources.AccountInactive, tenants.AccessNotDelivered)
	e.Deliver(apHost)
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, WorkHostKeys: []string{ed25519Line(t)}})
	if len(e.AccessPoint(apHost).Spec.Accounts) != 1 {
		t.Fatal("no account")
	}
}

// The inactive reasons of 03 §4.6, in order.
func TestInactiveReasons(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	setKey(t, e, id, ed25519Line(t))
	wantView(t, e, id, tenants.AccessNoAccessPoint, "")
	withAP(t, e)
	wantView(t, e, id, resources.AccountInactive, tenants.AccessWaitingForHostKey)
	hostKeys(t, e, id)
	wantView(t, e, id, resources.AccountPending, "")
	mutate := func(name, reason string, stmts ...string) {
		t.Helper()
		err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			for _, stmt := range stmts {
				if _, err := tx.Exec(e.Ctx, stmt, id); err != nil {
					return err
				}
			}
			if _, err := tenants.RecomputeAccounts(e.Ctx, tx, e.Vault, apHost); err != nil {
				return err
			}
			tn, err := tenants.Get(e.Ctx, tx, id)
			if err != nil {
				return err
			}
			v, err := tenants.View(e.Ctx, tx, e.Vault, tn, "203.0.113.121", resources.RevisionAccessPoint)
			if err != nil {
				return err
			}
			if v.State != resources.AccountInactive || v.Reason != reason {
				t.Errorf("%s: %s/%s, want Inactive/%s", name, v.State, v.Reason, reason)
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatal(err)
		}
	}
	mutate("not ever ready", tenants.AccessNotDelivered, `UPDATE tenants SET ever_ready = false WHERE id = $1`)
	mutate("no platform key", tenants.AccessNoPlatformKey, `UPDATE tenants SET platform_key_ct = NULL WHERE id = $1`)
	specAbsent := `UPDATE resources SET spec = jsonb_set(spec, '{state}', '"Absent"') WHERE kind = 'Tenant' AND name = $1`
	mutate("deleting", tenants.AccessDeleting, `UPDATE tenants SET phase = 'Deleting', ever_ready = false WHERE id = $1`, specAbsent)
	mutate("pending deletion first", tenants.AccessPendingDeletion, `UPDATE tenants SET phase = 'PendingDeletion', ever_ready = false, work_host_key = NULL WHERE id = $1`)
	mutate("not delivered before host key", tenants.AccessNotDelivered, `UPDATE tenants SET ever_ready = false, work_host_key = NULL WHERE id = $1`)
	mutate("host key before platform key", tenants.AccessWaitingForHostKey, `UPDATE tenants SET platform_key_ct = NULL, work_host_key = NULL WHERE id = $1`)
	mutate("spec absent", tenants.AccessDeleting, specAbsent)
}

// StoreWorkHostKey takes only an ed25519 key of a Ready status for the
// declared incarnation, once per incarnation, and never clears one.
func TestStoreWorkHostKey(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	spec := e.Spec(id)
	inc := spec.Work.Incarnation
	ed, ec := ed25519Line(t), ecdsaLine(t)
	st := func(inc int64, keys ...string) resources.TenantStatus {
		return resources.TenantStatus{Work: &resources.WorkStatus{Incarnation: inc, SSHHostKeys: keys}}
	}
	cases := []struct {
		name   string
		phase  string
		st     resources.TenantStatus
		stored bool
	}{
		{"not ready", resources.TenantProvisioning, st(inc, ed), false},
		{"no work status", resources.TenantReady, resources.TenantStatus{}, false},
		{"older incarnation", resources.TenantReady, st(inc-1, ed), false},
		{"no ed25519", resources.TenantReady, st(inc, ec), false},
		{"malformed ed25519", resources.TenantReady, st(inc, "ssh-ed25519 AAAA"), false},
		{"ready", resources.TenantReady, st(inc, ec, ed), true},
		{"again", resources.TenantReady, st(inc, ed25519Line(t)), false},
		{"no keys after", resources.TenantReady, st(inc), false},
	}
	for _, c := range cases {
		var got bool
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			var err error
			got, err = tenants.StoreWorkHostKey(e.Ctx, tx, id, c.phase, spec, c.st)
			return err
		}); err != nil {
			t.Fatal(c.name, err)
		}
		if got != c.stored {
			t.Fatalf("%s: stored %v", c.name, got)
		}
	}
	f, err := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	if err != nil || f.WorkHostKey == nil || *f.WorkHostKey != ed || *f.WorkHostKeyInc != inc {
		t.Fatalf("%+v %v", f, err)
	}
}

// A takeover gives back the access point's name and the accounts' keys
// without overwriting newer ones (03 §3.7).
func TestImportAccessPoint(t *testing.T) {
	e := setup(t)
	ids := readyN(t, e, 2)
	a, b := ids[0], ids[1]
	inc := e.Spec(a).Work.Incarnation
	keyA, keyB, hkA, hkB := ed25519Line(t), ed25519Line(t), ed25519Line(t), ed25519Line(t)
	dropKey(t, e, a) // a lost its key since the backup
	setKey(t, e, b, keyB) // b already has a key and a newer host key
	newer := ed25519Line(t)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET work_host_key = $2, work_host_key_inc = $3 WHERE id = $1`, b, newer, inc+1); err != nil {
		t.Fatal(err)
	}
	spec := fixture.AccessPointSpec()
	spec.Accounts = []resources.AccessAccount{
		{Tenant: a, WorkIncarnation: inc, WorkHostKey: hkA, AuthorizedKeys: []string{keyA}},
		{Tenant: b, WorkIncarnation: inc, WorkHostKey: hkB, AuthorizedKeys: []string{ed25519Line(t)}},
		{Tenant: "cc9999", WorkIncarnation: 1, WorkHostKey: hkB, AuthorizedKeys: []string{keyA}},
	}
	raw, err := resources.Canonicalize(spec)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		n, err = tenants.ImportAccessPoint(e.Ctx, tx, apHost, "ap-7", raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("restored %d", n)
	}
	fa, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, a)
	fb, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, b)
	if *fa.Key != keyA || *fa.WorkHostKey != hkA || *fa.WorkHostKeyInc != inc {
		t.Fatalf("a %+v", fa)
	}
	if *fb.Key != keyB || *fb.WorkHostKey != newer {
		t.Fatalf("b overwritten %+v", fb)
	}
	var next int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT ap_next_seq FROM hosts WHERE name = $1`, apHost).Scan(&next); err != nil || next != 8 {
		t.Fatalf("next seq %d %v", next, err)
	}
}
