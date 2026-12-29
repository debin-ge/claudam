package tenants_test

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	originpki "claudam/internal/control/meridian"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func managedGroup(t *testing.T) (*ctltest.Env, string) {
	e := setup(t)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	e.SetAgentRevision("metal-a", resources.RevisionMeridian)
	e.PutSoftware("meridian", resources.MeridianInstaller(0), resources.MeridianVerify)
	return e, provision(t, e, t.Name(), 1)[0]
}

func TestMeridianInstallationLocked(t *testing.T) {
	e, id := managedGroup(t)
	before := e.Spec(id).Work.Meridian
	if before == nil {
		t.Fatal("no binding")
	}
	for _, sw := range []*[]string{list(), list("nodejs")} {
		if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: sw}); err == nil {
			t.Fatal("removed bound installer")
		}
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	_, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs", "meridian")})
	if err == nil || len(e.Tenant(id).Services) != 0 {
		t.Fatal("editor accepted a closed port or reopened it")
	}
	spec := e.Spec(id)
	if spec.Work.Meridian == nil || *spec.Work.Meridian != *before || spec.Work.Software[1].Script != resources.MeridianInstaller(before.Port) {
		t.Fatal("binding drift")
	}
	spec.Work.Software = nil
	if resources.ValidateTenant(id, &spec) == nil {
		t.Fatal("unbound credential")
	}
}

func TestMeridianRequiresVerifiedInstall(t *testing.T) {
	e, id := managedGroup(t)
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	if _, _, _, ok := e.Routes.SubscriptionTarget(id); ok {
		t.Fatal("unverified installation selected")
	}
	reportManaged(e, id)
	if _, _, k, ok := e.Routes.SubscriptionTarget(id); !ok || !k.Valid() {
		t.Fatal("verified origin not ready")
	}
	// Recovery can restore the phase before the confirmed incarnation.
	e.Exec("UPDATE tenants SET meridian_ready_inc=0 WHERE id=$1", id)
	if err := e.Routes.Reload(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Routes.MeridianAt(id); ok {
		t.Fatal("restored phase alone authorized the origin")
	}
	reportManaged(e, id)
	if _, ok := e.Routes.MeridianAt(id); !ok {
		t.Fatal("verified origin not reactivated")
	}
}

func TestMeridianRejectsCustomAutoPort(t *testing.T) {
	e := setup(t)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	for i, script := range []string{portScript, resources.MeridianInstallMark + "\n" + portScript, resources.MeridianInstaller(0)} {
		e.PutSoftware("meridian", script, "true")
		id := provision(t, e, []string{"plain", "marker", "changed-verify"}[i], 1)[0]
		e.WantPhase(id, tenants.Unschedulable, tenants.ReasonSoftwareInvalid)
		if len(e.Tenant(id).Services) > 0 {
			t.Fatal("unverified auto-port opened")
		}
	}
}

func TestMeridianRecoverPortMark(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{true: "managed", false: "manual"}[managed], func(t *testing.T) {
			var e *ctltest.Env
			var id string
			if managed {
				e, id = managedGroup(t)
				e.Deliver("metal-a")
				reportManaged(e, id)
			} else {
				e, id = withMeridian(t)
			}
			p := markedPort(t, e.Tenant(id))
			doc, err := resources.Canonicalize(e.Spec(id))
			if err != nil {
				t.Fatal(err)
			}
			e.Exec("UPDATE tenants SET service_ports='[]', meridian_ready_inc=NULL WHERE id=$1", id)
			e.Exec("DELETE FROM meridian_ports WHERE tenant_id=$1", id)
			if _, err := importIn(e, id, doc); err != nil {
				t.Fatal(err)
			}
			if err := e.Routes.Reload(e.Ctx); err != nil {
				t.Fatal(err)
			}
			if open(e, id, p) != "" {
				t.Fatal("unconfirmed port not held")
			}
			if _, err = e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{{Port: p, Protocol: "http", Held: ptr(false)}}); err == nil {
				t.Fatal("lost reservation")
			}
			if _, err = e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil {
				t.Fatal(err)
			}
			if _, err = e.Tenants.SetServicePorts(e.Ctx, id, ports(p)); err == nil {
				t.Fatal("close and reopen lost reservation")
			}
		})
	}
}

func reportManaged(e *ctltest.Env, id string) {
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, VerifiedMeridian: true})
}

func TestMeridianClosedPortSurvivesTakeover(t *testing.T) {
	e, id := withMeridian(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	spec := e.Spec(id)
	doc, err := resources.Canonicalize(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Work.MeridianPorts = nil
	without, err := resources.Canonicalize(spec)
	if err != nil || resources.CheckMutability(resources.KindTenant, doc, without) == nil {
		t.Fatal("allowed same-generation reservation loss")
	}
	e.Exec("UPDATE tenants SET meridian_ready_inc=NULL WHERE id=$1", id)
	e.Exec("DELETE FROM meridian_ports WHERE tenant_id=$1", id)
	if _, err := importIn(e, id, doc); err != nil {
		t.Fatal(err)
	}
	if e.Count("SELECT count(*) FROM meridian_ports WHERE tenant_id=$1 AND port=3456", id) != 1 {
		t.Fatal("closed port history missing after import")
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err == nil {
		t.Fatal("reopened a protected port after takeover")
	}
	// The route loader must also check the declaration independently.
	e.Exec("DELETE FROM meridian_ports WHERE tenant_id=$1", id)
	e.Exec(`UPDATE tenants SET service_ports='[{"port":3456,"protocol":"http"}]' WHERE id=$1`, id)
	if err := e.Routes.Reload(e.Ctx); err != nil || open(e, id, 3456) != "" {
		t.Fatal("route loader ignored closed port history", err)
	}
}

// The raw SQL inside the encrypted archive must not expose an instance
// credential. Restoration keeps the TLS identity but revokes user keys.
func TestMeridianBackupIdentity(t *testing.T) {
	e, id := managedGroup(t)
	e.Deliver("metal-a")
	reportManaged(e, id)
	at, tag, origin, ok := e.Routes.SubscriptionTarget(id)
	if !ok || !origin.Valid() {
		t.Fatal("missing origin")
	}
	_, user := newKey(t, e, id, "backup")
	var dump bytes.Buffer
	if err := pgtest.Dump(e.DB.Pool.Config().ConnString())(e.Ctx, &dump); err != nil {
		t.Fatal(err)
	}
	for _, sensitive := range []string{origin.Key, user, "PRIVATE KEY-----"} {
		if bytes.Contains(dump.Bytes(), []byte(sensitive)) || bytes.Contains(dump.Bytes(), []byte(hex.EncodeToString([]byte(sensitive)))) {
			t.Fatal("credential exposed by database dump")
		}
	}
	db, err := pg.Open(e.Ctx, pgtest.Restore(t, dump.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Tx(e.Ctx, func(tx pgx.Tx) error {
		ca, err := originpki.PublicRoot(e.Ctx, tx, e.Vault)
		if err == nil && string(ca) != origin.CA {
			t.Error("changed CA on restore")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := tenants.Routes{DB: db, Vault: e.Vault}
	if err := r.Reload(e.Ctx); err != nil {
		t.Fatal(err)
	}
	a, name, restored, ok := r.SubscriptionTarget(id)
	if !ok || a != at || name != tag || restored != origin {
		t.Fatal("origin not recovered from encrypted secret")
	}
	var keys, ports int
	if err := db.Pool.QueryRow(e.Ctx, `SELECT (SELECT count(*) FROM meridian_keys), (SELECT count(*) FROM meridian_ports WHERE tenant_id=$1 AND port=$2)`, id, int(at.Port())).Scan(&keys, &ports); err != nil || keys != 0 || ports != 1 {
		t.Fatal("incorrect user keys or port reservations after restore", err)
	}
}
