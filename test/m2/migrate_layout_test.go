package m2

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/agentclient"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
)

// newLayoutInfo answers /v1/info as an agent of schema revision 4 in the
// new layout (no 9443 here).
func newLayoutInfo(_ context.Context, h pg.Host, _ string) (agentclient.Info, error) {
	return agentclient.Info{Version: "1.0.0", SchemaRevision: 4, Node: h.Name, HostNumber: h.HostNumber, Layout: "claudam-agent"}, nil
}

// 03 §4.3 migrate-layout through the API: confirm and the agent's revision
// are checked before the host is touched; on a host already in the new
// layout it runs every step, changes nothing and records
// CP_HOST_LAYOUT_MIGRATED. The full migration of an old layout, its
// rollback and its interruptions are tested in internal/control/enroll.
func TestMigrateLayoutAPI(t *testing.T) {
	e := start(t)
	ctx := context.Background()
	if st, body := e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve01"}); st != http.StatusNotFound {
		t.Fatalf("unknown host: %d %v", st, body)
	}
	if st, body := e.register([]string{e.ssh.Fingerprint()}); st != http.StatusCreated {
		t.Fatalf("register: %d %v", st, body)
	}
	if st, _ := e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve01"}); st != http.StatusConflict {
		t.Fatalf("before enrollment: %d", st)
	}
	if st, body := e.call("POST", "/api/v1/hosts/pve01/enroll", map[string]any{"rootPassword": password}); st != http.StatusAccepted {
		t.Fatalf("enroll: %d %v", st, body)
	}
	e.waitHost(func(h map[string]any) bool { return h["phase"] == "Converging" })

	if st, _ := e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{}); st != http.StatusBadRequest {
		t.Fatalf("without confirm: %d", st)
	}
	if st, _ := e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve02"}); st != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d", st)
	}
	// migrate-objects is refused while the host is taken (03 §4.3).
	release, ok := e.app.Enroll.Reserve("pve01")
	if !ok {
		t.Fatal("host busy after enrollment")
	}
	st, body := e.call("POST", "/api/v1/hosts/pve01/migrate-objects", map[string]any{"confirm": "pve01"})
	if er, _ := body["error"].(map[string]any); st != http.StatusConflict || er["details"].(map[string]any)["reason"] != "HostBusy" {
		t.Fatalf("migrate-objects during a layout migration: %d %v", st, body)
	}
	release()

	cmds := e.ssh.Commands()
	// The agent has not reported a revision yet.
	st, body = e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve01"})
	if er, _ := body["error"].(map[string]any); st != http.StatusConflict || !strings.Contains(er["message"].(string), "schema revision 4") {
		t.Fatalf("agent too old: %d %v", st, body)
	}
	if e.ssh.Commands() != cmds {
		t.Fatal("refused request reached the host")
	}

	// What a host enrolled in the new layout has: its PVE identity and
	// the token file (the fake init does not make them).
	secret := "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	pve, _ := json.Marshal(map[string]any{
		"roles":    map[string]string{"ClaudamAgent": "Sys.Audit,VM.Audit"},
		"users":    map[string]any{"claudam-agent@pve": map[string]any{"comment": "claudam agent", "tokens": map[string]any{"agent": map[string]any{"privsep": 0}}}},
		"acl":      []map[string]any{{"path": "/", "type": "user", "ugid": "claudam-agent@pve", "roleid": "ClaudamAgent", "propagate": 1}},
		"tokencfg": map[string]string{"claudam-agent@pve!agent": secret},
	})
	_ = os.WriteFile(filepath.Join(e.ssh.Fake, "pve.json"), pve, 0o644)
	_ = os.WriteFile(e.ssh.Root+"/etc/claudam-agent/pve-token", []byte("claudam-agent@pve!agent="+secret+"\n"), 0o400)
	pj, _ := json.Marshal(map[string]any{"node": "pve01", "pass": true, "checks": []any{map[string]any{"id": "token.permissions", "required": true, "result": "Pass"}}})
	_ = os.WriteFile(filepath.Join(e.ssh.Fake, "probe.json"), pj, 0o644)
	if err := e.app.DB.UpdateAgentInfo(ctx, "pve01", "1.0.0", 4, "boot-1"); err != nil {
		t.Fatal(err)
	}
	callsBefore := e.ssh.Calls()
	st, body = e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve01"})
	if st != http.StatusAccepted || body["name"] != "pve01" || body["migrateLayout"] != "started" {
		t.Fatalf("migrate-layout: %d %v", st, body)
	}
	h := e.waitHost(func(h map[string]any) bool {
		en, _ := h["enrollment"].(map[string]any)
		return en["running"] == false && strings.HasPrefix(en["step"].(string), "MigrateLayout/")
	})
	if en := h["enrollment"].(map[string]any); en["step"] != "MigrateLayout/Done" || en["error"] != nil || h["phase"] != "Converging" {
		t.Fatalf("host after the migration: %v", h)
	}
	calls := strings.TrimPrefix(e.ssh.Calls(), callsBefore)
	for _, c := range []string{"pvesh create", "pvesh set", "pvesh delete", "systemctl stop", "systemctl start", "systemctl disable"} {
		if strings.Contains(calls, c) {
			t.Fatalf("a host in the new layout was changed (%s):\n%s", c, calls)
		}
	}
	var details string
	if err := e.app.DB.Pool.QueryRow(ctx, `SELECT details::text FROM events WHERE code = 'CP_HOST_LAYOUT_MIGRATED'`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, `"changed": []`) {
		t.Fatalf("event details %s", details)
	}
	var audits int
	_ = e.app.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE path = '/api/v1/hosts/pve01/migrate-layout'`).Scan(&audits)
	if audits == 0 {
		t.Fatal("migrate-layout not audited")
	}
	var n int
	_ = e.app.DB.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM events x WHERE x::text LIKE '%'||$1||'%') + (SELECT count(*) FROM audit_log x WHERE x::text LIKE '%'||$1||'%')
		+ (SELECT count(*) FROM hosts x WHERE x::text LIKE '%'||$1||'%')`, secret).Scan(&n)
	if n != 0 || strings.Contains(e.logs.String(), secret) || strings.Contains(e.ssh.Commands(), secret) {
		t.Fatal("token secret left the host")
	}

	// A HostConfig in the new family that the agent has not converged: an
	// object migration on its way refuses the layout migration.
	spec := fixture.HostConfigSpec()
	spec.Identity.Node = "pve01"
	sb, err := resources.Canonicalize(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.app.DB.Tx(ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(ctx, tx, "pve01", resources.KindHostConfig, "pve01", sb, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	callsBefore = e.ssh.Calls()
	st, body = e.call("POST", "/api/v1/hosts/pve01/migrate-layout", map[string]any{"confirm": "pve01"})
	if er, _ := body["error"].(map[string]any); st != http.StatusConflict || !strings.Contains(er["message"].(string), "object migration") {
		t.Fatalf("migrate-layout during an object migration: %d %v", st, body)
	}
	if e.ssh.Calls() != callsBefore {
		t.Fatal("refused request reached the host")
	}
}
