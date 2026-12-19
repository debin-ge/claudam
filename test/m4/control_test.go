// Package m4 holds the M4 acceptance tests that need claudam-control and an
// agent process: the template API (03 §4.4), VMID and build address
// allocation, the Ubuntu checksum lookup and default templates. The
// Template controller itself is tested in-process against test/fakepve
// (internal/agent/controllers/template).
package m4

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/api"
	"claudam/internal/control/app"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/harness"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const (
	ubuntuDir = "https://cloud-images.ubuntu.com/releases/noble/release-20261017/"
	ubuntuSum = "3f2c6e1b8a9d0c4e5f6a7b8c9d0e1f2a3b4c5d6e7f8091a2b3c4d5e6f7a8b9c0"
)

func controlEnv(t *testing.T) (*harness.Env, *harness.Control) {
	t.Helper()
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir, func(cfg *app.Config) {
		cfg.TuneAPI = func(s *api.Server) {
			s.Fetch = func(_ context.Context, u string) ([]byte, error) {
				if u != ubuntuDir+"SHA256SUMS" {
					return nil, fmt.Errorf("unexpected fetch %s", u)
				}
				return []byte("0000000000000000000000000000000000000000000000000000000000000000 *ubuntu-24.04-server-cloudimg-arm64.img\n" +
					ubuntuSum + " *ubuntu-24.04-server-cloudimg-amd64.img\n"), nil
			}
		}
	})
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	return e, c
}

type created struct {
	Host       string                 `json:"host"`
	Name       string                 `json:"name"`
	Generation int64                  `json:"generation"`
	Spec       resources.TemplateSpec `json:"spec"`
}

func postTemplate(t *testing.T, c *harness.Control, body map[string]any) created {
	t.Helper()
	st, b := c.API("POST", "/api/v1/templates", body, nil)
	if st != 201 {
		t.Fatalf("post template: %d %s", st, b)
	}
	var out created
	harness.MustJSON(t, b, &out)
	return out
}

func gatewayBody() map[string]any {
	gw := fixture.GatewayTemplateSpec()
	return map[string]any{"host": harness.Node, "role": "Gateway",
		"image":   map[string]any{"url": gw.Image.URL, "checksum": gw.Image.Checksum},
		"singBox": map[string]any{"url": gw.Recipe.SingBox.URL, "checksum": gw.Recipe.SingBox.Checksum}}
}

func TestTemplateAPI(t *testing.T) {
	e, c := controlEnv(t)
	month := time.Now().UTC()
	stem := fmt.Sprintf("%d.%d.", month.Year(), int(month.Month()))

	// A gateway template: name, VMID, build address and defaults filled in.
	gw := postTemplate(t, c, gatewayBody())
	lo := harness.HostNumber*10000 + 9000
	if gw.Name != "gw-"+stem+"1" || gw.Spec.VMID != lo || gw.Spec.BuildAddress != fmt.Sprintf("10.200.%d.2/24", harness.HostNumber) ||
		gw.Spec.Image.Filename != "generic_alpine-3.24.1-x86_64-bios-tiny-r0.qcow2" || gw.Spec.Recipe.Version != gwapi.RecipeVersion ||
		gw.Spec.Sizes != (resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2}) {
		t.Fatalf("gateway template %+v", gw)
	}
	// Delivered; the agent reports it (Pending: the test agent has no
	// HostConfig controller, so the host prerequisites never hold).
	e.WaitPhase(resources.KindTemplate, gw.Name, resources.TemplatePending, 1, 15*time.Second)
	c.WaitMirror(resources.KindTemplate, gw.Name, resources.TemplatePending, 1, 15*time.Second)

	// A work template without a checksum: read once from SHA256SUMS; the
	// .img is renamed .qcow2; the next VMID and the next free address.
	work := postTemplate(t, c, map[string]any{"host": harness.Node, "role": "Work",
		"image": map[string]any{"url": ubuntuDir + "ubuntu-24.04-server-cloudimg-amd64.img"}})
	if work.Name != "work-"+stem+"1" || work.Spec.VMID != lo+1 || work.Spec.Image.Checksum != "sha256:"+ubuntuSum ||
		work.Spec.Image.Filename != "ubuntu-24.04-server-cloudimg-amd64.qcow2" || work.Spec.BuildAddress != fmt.Sprintf("10.200.%d.3/24", harness.HostNumber) ||
		work.Spec.Recipe.SingBox != nil {
		t.Fatalf("work template %+v", work)
	}
	gw2 := postTemplate(t, c, gatewayBody())
	if gw2.Name != "gw-"+stem+"2" || gw2.Spec.VMID != lo+2 {
		t.Fatalf("second gateway template %+v", gw2)
	}

	// Refused requests.
	for _, tc := range []struct {
		body   map[string]any
		status int
	}{
		{map[string]any{"host": harness.Node, "role": "Gateway", "image": map[string]any{"url": "https://x.example/a.qcow2", "checksum": "sha256:" + strings.Repeat("a", 64)}}, 400},
		{map[string]any{"host": harness.Node, "role": "Work", "image": map[string]any{"url": "http://x.example/a.img", "checksum": "sha256:" + strings.Repeat("a", 64)}}, 400},
		{map[string]any{"host": harness.Node, "role": "Work", "image": map[string]any{"url": "https://x.example/a.iso", "checksum": "sha256:" + strings.Repeat("a", 64)}}, 400},
		{map[string]any{"host": "nope", "role": "Work", "image": map[string]any{"url": "https://x.example/a.img", "checksum": "sha256:" + strings.Repeat("a", 64)}}, 404},
	} {
		if st, b := c.API("POST", "/api/v1/templates", tc.body, nil); st != tc.status {
			t.Fatalf("%v: %d %s", tc.body, st, b)
		}
	}

	// The list shows all three with their mirrored phase.
	st, b := c.API("GET", "/api/v1/templates", nil, nil)
	if st != 200 || !strings.Contains(string(b), `"name":"`+gw.Name+`"`) || !strings.Contains(string(b), `"name":"`+work.Name+`"`) ||
		!strings.Contains(string(b), `"phase":"Pending"`) {
		t.Fatalf("list: %d %s", st, b)
	}

	// Default templates: roles must match.
	if st, b := c.API("PUT", "/api/v1/hosts/"+harness.Node+"/default-templates", map[string]any{"gateway": work.Name, "work": gw.Name}, nil); st != 400 {
		t.Fatalf("swapped defaults: %d %s", st, b)
	}
	if st, b := c.API("PUT", "/api/v1/hosts/"+harness.Node+"/default-templates", map[string]any{"gateway": gw.Name, "work": work.Name}, nil); st != 200 {
		t.Fatalf("defaults: %d %s", st, b)
	}

	// Retry is an action bound to the current generation.
	st, b = c.API("POST", "/api/v1/templates/"+gw.Name+"/actions/retry", map[string]any{"scope": "Steps"}, nil)
	if st != 202 {
		t.Fatalf("retry: %d %s", st, b)
	}
	var acc struct {
		ActionID string `json:"actionId"`
	}
	harness.MustJSON(t, b, &acc)
	if rec := e.WaitAction(acc.ActionID, 15*time.Second); rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("retry action %+v", rec)
	}

	// Delete: host required; a default is refused; a template a tenant
	// uses is refused with TemplateInUse; otherwise it is retired.
	if st, _ := c.API("DELETE", "/api/v1/templates/"+gw2.Name, nil, nil); st != 400 {
		t.Fatalf("delete without host: %d", st)
	}
	if st, b := c.API("DELETE", "/api/v1/templates/"+gw.Name+"?host="+harness.Node, nil, nil); st != 409 {
		t.Fatalf("delete default: %d %s", st, b)
	}
	tenant := fixture.TenantSpec()
	tenant.Templates.Gateway = gw2.Name
	c.Declare(resources.KindTenant, fixture.TenantID, tenant)
	st, b = c.API("DELETE", "/api/v1/templates/"+gw2.Name+"?host="+harness.Node, nil, nil)
	if st != 409 || harness.ErrorCode(b) != resources.CodeTemplateInUse {
		t.Fatalf("delete in use: %d %s", st, b)
	}
	tenant.Templates.Gateway = gw.Name
	c.Declare(resources.KindTenant, fixture.TenantID, tenant)
	st, b = c.API("DELETE", "/api/v1/templates/"+gw2.Name+"?host="+harness.Node, nil, nil)
	if st != 200 || !strings.Contains(string(b), `"generation":2`) {
		t.Fatalf("delete: %d %s", st, b)
	}
	c.WaitMirror(resources.KindTemplate, gw2.Name, resources.TemplateRetired, 2, 15*time.Second)

	// VMIDs are never reused: the next template takes a new one.
	gw3 := postTemplate(t, c, gatewayBody())
	if gw3.Spec.VMID != lo+3 || gw3.Name != "gw-"+stem+"3" {
		t.Fatalf("after retire %+v", gw3)
	}
	// Delivery is asynchronous: wait for the agent to hold it.
	var spec json.RawMessage
	deadline := time.Now().Add(15 * time.Second)
	for {
		st, _, raw := e.Resource(resources.KindTemplate, gw3.Name)
		if st == 200 {
			spec = raw
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent does not hold %s: %d", gw3.Name, st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The retired template is removed from the agent and marked purged
	// (03 §3.2).
	for {
		st, _, _ := e.Resource(resources.KindTemplate, gw2.Name)
		r, err := c.DB.GetResource(context.Background(), harness.Node, resources.KindTemplate, gw2.Name)
		if st == 404 && err == nil && r.DeletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retired %s not purged: agent %d, %v %+v", gw2.Name, st, err, r.DeletedAt)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(string(spec), fmt.Sprintf(`"vmid":%d`, lo+3)) {
		t.Fatalf("agent spec %s", spec)
	}
}
