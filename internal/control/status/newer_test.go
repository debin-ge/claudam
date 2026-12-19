package status_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

// 06 M10 "升级": the control plane takes the status of an agent newer
// than itself. The tenth step WorkSoftwareInstalled, its reasons and
// details and status.work.software are what M10 added; LaterStep and
// laterField stand for whatever a later revision adds. Names are written
// out, not taken from internal/resources, so that the same test runs on
// a control plane from before M10 (10 M10, the review after M10-07): the
// phase follows the agent's, a failure of a step it does not know is a
// failure reason like any other, the work host key is still stored, and
// the mirror keeps everything (jsonb: by content, not bytes).
func TestStatusFromNewerAgent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 2)
	id := provision(t, e, "k", 1)[0]
	e.Deliver("metal-a")
	e.WantPhase(id, tenants.Declared, "")
	gen, inc, ep := e.Gen(id), e.Spec(id).Work.Incarnation, endpoint(e, id)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	hostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))

	type m = map[string]any
	cond := func(typ, class, status, reason string, details m) m {
		c := m{"type": typ, "class": class, "status": status, "reason": reason, "message": "",
			"observedGeneration": gen, "lastTransitionTime": "2026-12-17T10:00:00Z"}
		if details != nil {
			c["details"] = details
		}
		return c
	}
	report := func(phase string, everReady bool, install m, software []m, hostKeys []string) {
		t.Helper()
		work := m{"vmid": 11001, "incarnation": inc, "power": "running", "template": "work-u2404", "software": software}
		if hostKeys != nil {
			work["sshHostKeys"] = hostKeys
		}
		b, err := json.Marshal(m{
			"observedGeneration": gen, "phase": phase, "everReady": everReady,
			"conditions": []m{
				cond("ProxyVerified", "Step", "True", "Pass", m{"proxy": ep, "egressIP": "1.2.3.230"}),
				install,
				cond("LaterStep", "Step", "True", "Done", nil),
			},
			"work":       work,
			"laterField": m{"anything": []int{1, 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.ReportTenantStatus(id, phase, b)
	}

	report("Provisioning", false,
		cond("WorkSoftwareInstalled", "Step", "False", "InProgress", nil),
		[]m{{"name": "nodejs", "revision": 1, "state": "Done", "seconds": 19}, {"name": "meridian", "revision": 1, "state": "Running", "seconds": 140}}, nil)
	e.WantPhase(id, tenants.Converging, "")

	report("Failed", false,
		cond("WorkSoftwareInstalled", "Step", "False", "RetryBudgetExhausted",
			m{"item": "meridian", "revision": 1, "stage": "script", "exit": 7, "seconds": 3, "logTail": "npm ERR! <script>x</script>\n"}),
		[]m{{"name": "nodejs", "revision": 1, "state": "Done", "seconds": 19}, {"name": "meridian", "revision": 1, "state": "Failed", "seconds": 3}}, nil)
	e.WantPhase(id, tenants.Failed, "RetryBudgetExhausted")

	report("Ready", true,
		cond("WorkSoftwareInstalled", "Step", "True", "Done", nil),
		[]m{{"name": "nodejs", "revision": 1, "state": "Done", "seconds": 19}, {"name": "meridian", "revision": 1, "state": "Done", "seconds": 41}},
		[]string{hostKey})
	tn := e.WantPhase(id, tenants.Ready, "")
	if !tn.EverReady || tn.DeliveredAt == nil {
		t.Fatalf("ready %+v", tn)
	}
	f, err := tenants.GetAccessFields(e.Ctx, e.DB.Pool, id)
	if err != nil || f.WorkHostKey == nil || *f.WorkHostKey != hostKey {
		t.Fatalf("work host key %v %+v", err, f)
	}

	s, err := e.DB.GetStatus(e.Ctx, "metal-a", resources.KindTenant, id)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Conditions []struct{ Type string } `json:"conditions"`
		Work       struct {
			Software []struct{ Name, State string } `json:"software"`
		} `json:"work"`
		LaterField struct{ Anything []int } `json:"laterField"`
	}
	if err := json.Unmarshal(s.Status, &got); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, c := range got.Conditions {
		types = append(types, c.Type)
	}
	if strings.Join(types, ",") != "ProxyVerified,WorkSoftwareInstalled,LaterStep" || len(got.Work.Software) != 2 ||
		got.Work.Software[1].State != "Done" || len(got.LaterField.Anything) != 2 {
		t.Fatalf("mirror %s", s.Status)
	}
}
