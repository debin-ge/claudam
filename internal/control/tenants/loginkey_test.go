package tenants_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

// The login key the platform generates for a tenant (08 rule 5.18, 06 M10
// "登录密钥"). Every key here is generated at run time.

// loginKey opens the stored login private key and checks it is the
// registered key's pair.
func loginKey(t *testing.T, e *ctltest.Env, id string) []byte {
	t.Helper()
	pemBytes, fp, err := tenants.LoginPrivateKey(e.Ctx, e.DB.Pool, e.Vault, id)
	if err != nil {
		t.Fatalf("login key of %s: %v", id, err)
	}
	signer, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	f, err := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	if err != nil || f.Key == nil {
		t.Fatalf("no registered key: %v", err)
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	if pub != *f.Key || fp != tenants.KeyFingerprint(*f.Key) || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("private key does not match the registered %q", *f.Key)
	}
	if _, err := tenants.ParseAccessKey(*f.Key); err != nil {
		t.Fatalf("registered key fails 02 §10.1: %v", err)
	}
	return pemBytes
}

func noStoredKey(t *testing.T, e *ctltest.Env, id string) {
	t.Helper()
	_, _, err := tenants.LoginPrivateKey(e.Ctx, e.DB.Pool, e.Vault, id)
	var re *resources.Error
	if !errors.As(err, &re) || re.Code != resources.CodeNotFound || re.Details["reason"] != tenants.ReasonNoStoredKey {
		t.Fatalf("%s: want NotFound/NoStoredKey, got %v", id, err)
	}
}

func keyView(t *testing.T, e *ctltest.Env, id string) *tenants.AccessKeyView {
	t.Helper()
	return view(t, e, id).Key
}

func TestNewLoginKey(t *testing.T) {
	k, err := tenants.NewLoginKey("aB3xQ9")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(k.PublicLine, " claudam-aB3xQ9") || tenants.LoginKeyFileName("aB3xQ9") != "claudam-aB3xQ9" {
		t.Fatalf("comment %q", k.PublicLine)
	}
	if !strings.HasPrefix(string(k.PrivatePEM), "-----BEGIN OPENSSH PRIVATE KEY-----\n") {
		t.Fatal("not an OpenSSH private key")
	}
	if _, err := ssh.ParsePrivateKey(k.PrivatePEM); err != nil {
		t.Fatal(err)
	}
}

// Scheduling generates the key: the public key is registered, the private
// key is stored and opens to its pair.
func TestLoginKeyAtScheduling(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	loginKey(t, e, id)
	kv := keyView(t, e, id)
	if kv == nil || kv.Source != tenants.KeySourceGenerated || !kv.PrivateKeyStored || kv.Comment != "claudam-"+id || kv.Type != resources.KeyTypeEd25519 {
		t.Fatalf("key view %+v", kv)
	}
	// Delivered with a work VM host key, the generated key is the account's.
	withAP(t, e)
	hostKeys(t, e, id)
	f, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	ap := e.AccessPoint(apHost)
	a, ok := tenants.Account(&ap, id)
	if !ok || len(a.AuthorizedKeys) != 1 || a.AuthorizedKeys[0] != *f.Key {
		t.Fatalf("account %+v %v", a, ok)
	}
}

// A key registered while Unschedulable is kept when the tenant is placed
// later: no login key is generated over it.
func TestLoginKeyKeepsEarlierKey(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-early", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	noStoredKey(t, e, id) // nothing generated before scheduling
	own := ed25519Line(t)
	setKey(t, e, id, own+" alice")
	e.AddProxies(10, 2)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if e.Tenant(id).Phase != tenants.Scheduled {
		t.Fatalf("phase %s", e.Tenant(id).Phase)
	}
	f, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	if *f.Key != own || f.PrivStored || *f.Source != tenants.KeySourceRegistered {
		t.Fatalf("own key overwritten: %+v", f)
	}
	noStoredKey(t, e, id)
}

// The sealed key is bound to its row and column: another tenant's
// ciphertext does not open.
func TestLoginKeySealBinding(t *testing.T) {
	e := setup(t)
	ids := readyN(t, e, 2)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants b SET access_key_priv_ct = a.access_key_priv_ct, access_key_priv_nonce = a.access_key_priv_nonce
		FROM tenants a WHERE a.id = $1 AND b.id = $2`, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tenants.LoginPrivateKey(e.Ctx, e.DB.Pool, e.Vault, ids[1]); err == nil {
		t.Fatal("tenant b opened tenant a's sealed key")
	}
}

// Registering, revoking, dropping and purging remove the stored private
// key; regenerating replaces it; reset-work, a gateway rebuild, a pending
// deletion and undelete keep it (03 §4.6, 05 §2.6).
func TestLoginKeyLifecycle(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	withAP(t, e)
	hostKeys(t, e, id)
	first := loginKey(t, e, id)
	f0, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)

	// Regenerate: a new pair, and the account follows.
	fp, err := e.Tenants.GenerateAccessKey(e.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	second := loginKey(t, e, id)
	f1, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	if string(second) == string(first) || *f1.Key == *f0.Key || fp != tenants.KeyFingerprint(*f1.Key) {
		t.Fatalf("regenerating kept the old key or gave the wrong fingerprint %q", fp)
	}
	ap := e.AccessPoint(apHost)
	if a, _ := tenants.Account(&ap, id); len(a.AuthorizedKeys) != 1 || a.AuthorizedKeys[0] != *f1.Key {
		t.Fatal("account kept the old key")
	}

	// reset-work keeps it: once the new incarnation is delivered and
	// reports its host key, the account comes back with the same key.
	if _, err := e.Tenants.ResetWork(e.Ctx, id, "", nil); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")
	hostKeys(t, e, id)
	ap = e.AccessPoint(apHost)
	if a, ok := tenants.Account(&ap, id); !ok || len(a.AuthorizedKeys) != 1 || a.AuthorizedKeys[0] != *f1.Key {
		t.Fatalf("account after reset-work %+v %v", a, ok)
	}
	// A gateway rebuild, a pending deletion and undelete keep it too.
	if _, err := e.Tenants.RebuildGateway(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); !isCode(err, resources.CodeConflict) {
		t.Fatalf("generate while PendingDeletion: %v", err)
	}
	if _, err := e.Tenants.Undelete(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	if string(loginKey(t, e, id)) != string(second) {
		t.Fatal("reset-work, a gateway rebuild or a deletion changed the key")
	}
	if f, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id); *f.Key != *f1.Key {
		t.Fatal("reset-work, a gateway rebuild or a deletion changed the public key")
	}

	// Drop: the public key and the account stay.
	if err := e.Tenants.DropLoginPrivateKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.DropLoginPrivateKey(e.Ctx, id); err != nil {
		t.Fatal("dropping twice:", err)
	}
	noStoredKey(t, e, id)
	if kv := keyView(t, e, id); kv == nil || kv.Source != tenants.KeySourceGenerated || kv.PrivateKeyStored {
		t.Fatalf("after drop %+v", kv)
	}

	// Registering the same key again makes it the tenant's own.
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	f2, _ := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	setKey(t, e, id, *f2.Key)
	noStoredKey(t, e, id)
	if kv := keyView(t, e, id); kv.Source != tenants.KeySourceRegistered {
		t.Fatalf("same key registered: %+v", kv)
	}

	// Registering another key, and revoking.
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	setKey(t, e, id, ed25519Line(t))
	noStoredKey(t, e, id)
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	dropKey(t, e, id)
	noStoredKey(t, e, id)
	var src *string
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT access_key_source FROM tenants WHERE id = $1`, id).Scan(&src)
	if src != nil {
		t.Fatalf("source after revoke %q", *src)
	}
}

// Purging clears the sealed key with the other private keys.
func TestLoginKeyPurge(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	loginKey(t, e, id)
	if _, err := e.Tenants.Destroy(e.Ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleted})
	e.WantPhase(id, tenants.Deleted, "")
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, "metal-a", id) }); err != nil {
		t.Fatal(err)
	}
	var stored bool
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT access_key_priv_ct IS NOT NULL OR access_key_priv_nonce IS NOT NULL FROM tenants WHERE id = $1`, id).Scan(&stored); err != nil || stored {
		t.Fatalf("purged tenant still holds its login key (%v)", err)
	}
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); !isCode(err, resources.CodeConflict) {
		t.Fatalf("generate on a purged tenant: %v", err)
	}
}

// A tenant without a host yet can be given a generated key too; it is
// only recorded.
func TestGenerateUnscheduled(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-u", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	loginKey(t, e, id)
	e.AddProxies(10, 2)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	loginKey(t, e, id) // kept, not replaced by the scheduler
	if kv := keyView(t, e, id); kv.Source != tenants.KeySourceGenerated {
		t.Fatalf("%+v", kv)
	}
}
