package sync

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	gosync "sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/secrets"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// fakeDeliverer is an agent that takes everything. Its release state is
// a confirmed 1.0.0 unless release is set.
type fakeDeliverer struct {
	fakeAgent
	pmu      gosync.Mutex
	putSecs  []string // name/type
	putRes   []string // kind/name
	release  *agentclient.ReleaseState
	releases int // GetRelease calls
}

func (f *fakeDeliverer) GetRelease(context.Context) (agentclient.ReleaseState, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	f.releases++
	if f.release != nil {
		return *f.release, nil
	}
	return agentclient.ReleaseState{Running: json.RawMessage(`"1.0.0"`), LastConfirmed: json.RawMessage(`"1.0.0"`),
		State: resources.AgentRunning}, nil
}

func (f *fakeDeliverer) PutSecret(_ context.Context, name string, version int64, body []byte) (bool, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	typ := "?"
	switch {
	case strings.Contains(string(body), `"type":"SSHPrivateKey"`):
		typ = resources.SecretSSHPrivateKey
	case strings.Contains(string(body), `"type":"PasswordHash"`):
		typ = resources.SecretPasswordHash
	case strings.Contains(string(body), `"type":"ProxyCredentials"`):
		typ = resources.SecretProxyCredentials
	}
	f.putSecs = append(f.putSecs, name+"/"+typ)
	return true, nil
}

func (f *fakeDeliverer) PutResource(_ context.Context, kind, name, _ string, gen int64, _ []byte, digest string) (agentclient.PutResult, error) {
	f.pmu.Lock()
	defer f.pmu.Unlock()
	f.putRes = append(f.putRes, kind+"/"+name)
	return agentclient.PutResult{Generation: gen, SpecDigest: digest}, nil
}

func (f *fakeDeliverer) SubmitAction(context.Context, []byte) (resources.ActionRecord, error) {
	return resources.ActionRecord{}, nil
}

func newDeliverer() *fakeDeliverer {
	return &fakeDeliverer{fakeAgent: fakeAgent{removed: map[string]bool{}, inUse: map[string]bool{}}}
}

func edLine(t *testing.T) string {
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

// withAccount walks one tenant to Ready with a work VM host key, sets up
// the access point and registers a key: the tenant has an account.
func withAccount(t *testing.T, e *ctltest.Env) (string, *hostSync) {
	t.Helper()
	id := provision(t, e, 1)[0]
	ep := e.Proxy(*e.Tenant(id).ProxyID).Endpoint()
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", ep, "1.2.3.240"), WorkHostKeys: []string{edLine(t)}})
	e.CreateAccessPoint("metal-a", 1)
	k, err := tenants.ParseAccessKey(edLine(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.SetAccessKey(e.Ctx, id, k); err != nil {
		t.Fatal(err)
	}
	if n := len(e.AccessPoint("metal-a").Spec.Accounts); n != 1 {
		t.Fatalf("%d accounts", n)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &hostSync{s: New(Config{DB: e.DB, Keys: e.Keys, Log: log, Hooks: Hooks{OnDelivered: e.Status.OnDelivered, OnPurged: e.Status.OnPurged}}),
		name: "metal-a", log: log}
	return id, h
}

func secretState(t *testing.T, e *ctltest.Env, name string, version int64) (delivered, purged bool) {
	t.Helper()
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT delivered, purged_at IS NOT NULL FROM secrets WHERE host = 'metal-a' AND name = $1 AND version = $2`,
		name, version).Scan(&delivered, &purged); err != nil {
		t.Fatalf("%s/%d: %v", name, version, err)
	}
	return delivered, purged
}

// An agent of schema revision 1 gets neither the access point, nor the
// Access template, nor the SSH private keys; everything else is delivered
// and the secret cleanup still runs. Once the agent is new enough they
// follow (03 §3.2a).
func TestOldAgentWithheld(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.NoSoftware() // an old agent takes no tenant with install items
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 3)
	id, h := withAccount(t, e)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE resources SET delivered_generation = 0 WHERE kind = 'Template' AND name = $1`, fixture.AccessTemplateName); err != nil {
		t.Fatal(err)
	}
	// An unreferenced, delivered secret the cleanup should remove.
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		return secrets.Store(e.Ctx, tx, e.Vault, "metal-a", "rootpw-stray", 1, resources.SecretPasswordHash, resources.PasswordHashData{Hash: "$6$x$y"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE secrets SET delivered = true WHERE name = 'rootpw-stray'`); err != nil {
		t.Fatal(err)
	}
	// A Tenant change the old agent does get.
	if _, err := e.Tenants.RebuildGateway(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}

	e.SetAgentRevision("metal-a", resources.RevisionBase)
	ag := newDeliverer()
	if err := h.deliver(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	for _, s := range ag.putSecs {
		if strings.HasSuffix(s, "/"+resources.SecretSSHPrivateKey) {
			t.Fatalf("old agent got %s", s)
		}
	}
	if strings.Join(ag.putRes, ",") != "Tenant/"+id {
		t.Fatalf("old agent got %v", ag.putRes)
	}
	if _, purged := secretState(t, e, "rootpw-stray", 1); !purged || !contains(ag.secrets, "rootpw-stray") {
		t.Fatalf("cleanup did not run for the old agent: %v", ag.secrets)
	}
	for _, n := range []string{core.PlatformKeySecretName(id), core.AccessHostKeySecretName(id)} {
		if d, p := secretState(t, e, n, 1); d || p {
			t.Fatalf("%s delivered %v purged %v", n, d, p)
		}
	}

	// The Access template is of recipe 2 (claudam-ap), which takes the
	// revision of the renamed objects.
	e.SetAgentRevision("metal-a", resources.RevisionClaudamNames)
	ag = newDeliverer()
	if err := h.deliver(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	want := []string{core.AccessHostKeySecretName(id) + "/SSHPrivateKey", core.PlatformKeySecretName(id) + "/SSHPrivateKey"}
	if strings.Join(ag.putSecs, ",") != strings.Join(want, ",") {
		t.Fatalf("secrets %v want %v", ag.putSecs, want)
	}
	if strings.Join(ag.putRes, ",") != "Template/"+fixture.AccessTemplateName+",AccessPoint/ap-1" {
		t.Fatalf("resources %v", ag.putRes)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// An account that comes back between the agent's DELETE and the purge
// mark keeps its secret version and has it sent again (03 §3.2).
func TestSecretReferencedAgain(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 3)
	id, h := withAccount(t, e)
	key := e.AccessPoint("metal-a").Spec.Accounts[0].AuthorizedKeys[0]
	e.Deliver("metal-a")
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE secrets SET delivered = true`); err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.ClearAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")

	k, _ := tenants.ParseAccessKey(key)
	var once gosync.Once
	restore := faults.Set(func(p string) {
		if p != "sync:secret-deleted-before-purged" {
			return
		}
		once.Do(func() {
			if err := e.Tenants.SetAccessKey(e.Ctx, id, k); err != nil {
				t.Error(err)
			}
		})
	})
	ag := newDeliverer()
	err := h.cleanSecrets(e.Ctx, ag, resources.RevisionAccessPoint)
	restore()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{core.AccessHostKeySecretName(id), core.PlatformKeySecretName(id)}
	if strings.Join(ag.secrets, ",") != strings.Join(names, ",") {
		t.Fatalf("deleted on the agent: %v", ag.secrets)
	}
	a := e.AccessPoint("metal-a").Spec.Accounts
	if len(a) != 1 || a[0].PlatformKey.Version != 1 || a[0].HostKey.Version != 1 {
		t.Fatalf("accounts %+v", a)
	}
	for _, n := range names {
		if d, p := secretState(t, e, n, 1); d || p {
			t.Fatalf("%s delivered %v purged %v: the agent dropped it and it is referenced", n, d, p)
		}
	}
}

// A deleted access point is removed from the agent and purged; the next
// PATCH sets up a new one under the next name.
func TestAccessPointPurge(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 3)
	_, h := withAccount(t, e)
	if _, err := e.AccessPoints.Delete(e.Ctx, "metal-a"); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")
	ag := newDeliverer()
	if err := h.purge(e.Ctx, ag); err != nil || len(ag.resources) != 0 {
		t.Fatalf("purged before Deleted: %v %v", err, ag.resources)
	}
	e.ReportAccessPoint("metal-a", resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: resources.TenantDeleted}})
	if err := h.purge(e.Ctx, ag); err != nil || strings.Join(ag.resources, ",") != "AccessPoint/ap-1" {
		t.Fatalf("%v %v", err, ag.resources)
	}
	if r, err := e.DB.GetResource(e.Ctx, "metal-a", resources.KindAccessPoint, "ap-1"); err != nil || r.DeletedAt == nil {
		t.Fatalf("%v %+v", err, r)
	}
	// Its account secrets are no longer referenced.
	if err := h.cleanSecrets(e.Ctx, ag, resources.RevisionAccessPoint); err != nil {
		t.Fatal(err)
	}
	var live int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM secrets WHERE type = 'SSHPrivateKey' AND purged_at IS NULL`).Scan(&live); err != nil || live != 0 {
		t.Fatalf("%d SSH key secrets live: %v", live, err)
	}
	if ap := e.CreateAccessPoint("metal-a", 1); ap.Name != "ap-2" || len(ap.Spec.Accounts) != 1 || ap.Spec.Accounts[0].PlatformKey.Version != 2 {
		t.Fatalf("new access point %+v", ap)
	}
}
