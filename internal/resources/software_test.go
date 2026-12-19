package resources_test

import (
	"encoding/json"
	"strings"
	"testing"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

func tenantEnvelope(t *testing.T, s resources.TenantSpec) []byte {
	t.Helper()
	spec, err := resources.EncodeSpec(s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := resources.EncodeEnvelope(resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindTenant,
		Metadata: resources.Metadata{Name: fixture.TenantID, Host: fixture.Node, Generation: 1}, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A tenant with install items parses; one without them is byte for byte
// what it was before the field existed (02 §4.3).
func TestSoftwareParse(t *testing.T) {
	s := fixture.TenantSpec()
	before, _ := resources.EncodeSpec(s)
	if strings.Contains(string(before), "software") {
		t.Fatal("a tenant without install items carries the field")
	}
	s.Work.Software = fixture.SoftwareItems()
	p, err := resources.ParseEnvelope(tenantEnvelope(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Tenant.Work.Software; len(got) != 2 || got[1].Name != "meridian" || got[1].Script != s.Work.Software[1].Script {
		t.Fatalf("parsed %+v", got)
	}
}

// Every rule of 02 §4.3, one rejection each, with the field it names.
func TestSoftwareValidation(t *testing.T) {
	big := strings.Repeat("x", resources.SoftwareScriptMaxBytes)
	cases := []struct {
		name  string
		f     func(items *[]resources.SoftwareItem)
		field string
	}{
		{"name upper case", func(it *[]resources.SoftwareItem) { (*it)[0].Name = "NodeJS" }, "spec.work.software[0].name"},
		{"name starts with digit", func(it *[]resources.SoftwareItem) { (*it)[0].Name = "1node" }, "spec.work.software[0].name"},
		{"name with dot", func(it *[]resources.SoftwareItem) { (*it)[0].Name = "node.js" }, "spec.work.software[0].name"},
		{"name too long", func(it *[]resources.SoftwareItem) { (*it)[0].Name = "a" + strings.Repeat("b", 32) }, "spec.work.software[0].name"},
		{"duplicate name", func(it *[]resources.SoftwareItem) { (*it)[1].Name = "nodejs" }, "spec.work.software[1].name"},
		{"revision zero", func(it *[]resources.SoftwareItem) { (*it)[0].Revision = 0 }, "spec.work.software[0].revision"},
		{"script empty", func(it *[]resources.SoftwareItem) { (*it)[0].Script = "" }, "spec.work.software[0].script"},
		{"script non-ascii", func(it *[]resources.SoftwareItem) { (*it)[0].Script = "echo 安装\n" }, "spec.work.software[0].script"},
		{"script carriage return", func(it *[]resources.SoftwareItem) { (*it)[0].Script = "echo a\r\n" }, "spec.work.software[0].script"},
		{"script control byte", func(it *[]resources.SoftwareItem) { (*it)[0].Script = "echo \x1b[31m\n" }, "spec.work.software[0].script"},
		{"script too long", func(it *[]resources.SoftwareItem) { (*it)[0].Script = big + "x" }, "spec.work.software[0].script"},
		{"verify empty", func(it *[]resources.SoftwareItem) { (*it)[0].Verify = "" }, "spec.work.software[0].verify"},
		{"verify two lines", func(it *[]resources.SoftwareItem) { (*it)[0].Verify = "node -v\nnpm -v" }, "spec.work.software[0].verify"},
		{"verify too long", func(it *[]resources.SoftwareItem) { (*it)[0].Verify = strings.Repeat("x", 513) }, "spec.work.software[0].verify"},
		{"timeout low", func(it *[]resources.SoftwareItem) { (*it)[0].TimeoutSeconds = 59 }, "spec.work.software[0].timeoutSeconds"},
		{"timeout high", func(it *[]resources.SoftwareItem) { (*it)[0].TimeoutSeconds = 1801 }, "spec.work.software[0].timeoutSeconds"},
		{"too many items", func(it *[]resources.SoftwareItem) {
			*it = nil
			for i := 0; i < 17; i++ {
				*it = append(*it, resources.SoftwareItem{Name: "item" + string(rune('a'+i)), Revision: 1, Script: "true", Verify: "true", TimeoutSeconds: 60})
			}
		}, "spec.work.software"},
		{"scripts over 64 KiB", func(it *[]resources.SoftwareItem) {
			*it = nil
			for i := 0; i < 5; i++ {
				*it = append(*it, resources.SoftwareItem{Name: "item" + string(rune('a'+i)), Revision: 1, Script: big, Verify: "true", TimeoutSeconds: 60})
			}
		}, "spec.work.software"},
		{"timeouts over 3600 s", func(it *[]resources.SoftwareItem) {
			(*it)[0].TimeoutSeconds, (*it)[1].TimeoutSeconds = 1800, 1800
			*it = append(*it, resources.SoftwareItem{Name: "more", Revision: 1, Script: "true", Verify: "true", TimeoutSeconds: 60})
		}, "spec.work.software"},
	}
	for _, c := range cases {
		s := fixture.TenantSpec()
		s.Work.Software = fixture.SoftwareItems()
		c.f(&s.Work.Software)
		_, err := resources.ParseEnvelope(tenantEnvelope(t, s))
		if resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
			t.Errorf("%s: %v, want SchemaInvalidValue", c.name, err)
			continue
		}
		e, _ := resources.AsError(err)
		if f, _ := e.Details["field"].(string); f != c.field {
			t.Errorf("%s: field %q, want %q", c.name, f, c.field)
		}
		// The message names the field, never the script.
		if strings.Contains(e.Message, "安装") || strings.Contains(e.Message, "echo") {
			t.Errorf("%s: message repeats the text: %s", c.name, e.Message)
		}
	}
	// The limits themselves are allowed.
	s := fixture.TenantSpec()
	s.Work.Software = []resources.SoftwareItem{
		{Name: "a" + strings.Repeat("b", 31), Revision: 1, Script: big, Verify: strings.Repeat("v", 512), TimeoutSeconds: 1800},
		{Name: "tabs", Revision: 7, Script: "\tset -eu\n\ttrue\n", Verify: "true\t", TimeoutSeconds: 1800},
	}
	if _, err := resources.ParseEnvelope(tenantEnvelope(t, s)); err != nil {
		t.Fatalf("limits rejected: %v", err)
	}
}

// An explicit empty list is rejected: the control plane leaves the field
// out instead (02 §4.3). The struct encoder cannot produce one (omitempty),
// so the bytes are built by hand.
func TestSoftwareEmptyListRejected(t *testing.T) {
	spec, _ := resources.EncodeSpec(fixture.TenantSpec())
	var m map[string]any
	_ = json.Unmarshal(spec, &m)
	m["work"].(map[string]any)["software"] = []any{}
	canon, err := resources.Canonicalize(m)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := resources.EncodeEnvelope(resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindTenant,
		Metadata: resources.Metadata{Name: fixture.TenantID, Host: fixture.Node, Generation: 1}, Spec: canon})
	_, err = resources.ParseEnvelope(b)
	if e, ok := resources.AsError(err); !ok || e.Code != resources.CodeSchemaInvalidValue || e.Details["field"] != "spec.work.software" {
		t.Fatalf("empty list: %v", err)
	}
}

// Unknown and missing item fields are rejected like any other field; the
// description never travels to the agent.
func TestSoftwareStrictFields(t *testing.T) {
	s := fixture.TenantSpec()
	s.Work.Software = fixture.SoftwareItems()
	env := tenantEnvelope(t, s)
	for name, c := range map[string]struct{ from, to, code string }{
		"description": {`"name":"nodejs",`, `"description":"Node","name":"nodejs",`, resources.CodeSchemaUnknownField},
		"unknown":     {`"verify":"node --version && npm --version"`, `"verify":"node --version && npm --version","x":1`, resources.CodeSchemaUnknownField},
		"no timeout":  {`,"timeoutSeconds":600`, ``, resources.CodeSchemaMissingField},
	} {
		// Spec bytes are canonical, so the edit keeps them canonical only
		// if keys stay sorted; re-canonicalize the spec to be sure.
		var e resources.Envelope
		_ = json.Unmarshal(env, &e)
		spec := strings.Replace(string(e.Spec), c.from, c.to, 1)
		if spec == string(e.Spec) {
			t.Fatalf("%s: edit did not apply", name)
		}
		canon, err := resources.Canonicalize([]byte(spec))
		if err != nil {
			t.Fatal(err)
		}
		e.Spec = canon
		b, _ := resources.EncodeEnvelope(e)
		if _, err := resources.ParseEnvelope(b); resources.CodeOf(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
}

// Install items do not touch any step digest: the nine existing steps and
// the tenth have the same digests with and without them (02 §1.2, §4.3).
func TestSoftwareNotAnInput(t *testing.T) {
	s := fixture.TenantSpec()
	a, _ := resources.EncodeSpec(s)
	s.Work.Software = fixture.SoftwareItems()
	b, _ := resources.EncodeSpec(s)
	da, _ := resources.StepDigests(resources.KindTenant, a)
	db, _ := resources.StepDigests(resources.KindTenant, b)
	if len(da) != 10 {
		t.Fatalf("%d tenant steps, want 10", len(da))
	}
	for step, d := range da {
		if db[step] != d {
			t.Errorf("%s digest changed with install items", step)
		}
	}
	for _, st := range resources.TenantSteps {
		for _, in := range st.Inputs {
			if strings.HasPrefix(in, "work.software") || in == "work" {
				t.Errorf("%s takes %s as an input", st.Step, in)
			}
		}
	}
}

// The tenth step is last and is redone with every work VM step (02 §5).
func TestSoftwareStepTable(t *testing.T) {
	order := resources.StepOrder(resources.KindTenant)
	if order[len(order)-1] != resources.CondWorkSoftwareInstalled {
		t.Fatalf("step order %v", order)
	}
	want := map[string][]string{
		resources.CondWorkCreated:           {resources.CondWorkBooted, resources.CondWorkVerified, resources.CondWorkSoftwareInstalled},
		resources.CondWorkBooted:            {resources.CondWorkVerified, resources.CondWorkSoftwareInstalled},
		resources.CondWorkVerified:          {resources.CondWorkSoftwareInstalled},
		resources.CondWorkSoftwareInstalled: nil,
	}
	for _, st := range resources.TenantSteps {
		w, ok := want[st.Step]
		if !ok {
			continue
		}
		if strings.Join(st.Cascade, ",") != strings.Join(w, ",") {
			t.Errorf("%s cascades %v, want %v", st.Step, st.Cascade, w)
		}
		if st.Step == resources.CondWorkSoftwareInstalled && len(st.Inputs) != 0 {
			t.Errorf("WorkSoftwareInstalled has inputs %v", st.Inputs)
		}
	}
	for _, r := range []string{"InstallFailed", "InstallTimeout", "PostInstallCheckFailed", "GuestAgentTimeout", "RetryBudgetExhausted", "Paused"} {
		if !resources.ReasonAllowed(resources.KindTenant, resources.CondWorkSoftwareInstalled, resources.CondFalse, r) {
			t.Errorf("reason %s not allowed", r)
		}
	}
	if resources.ReasonAllowed(resources.KindTenant, resources.CondWorkSoftwareInstalled, resources.CondFalse, "ProbeFailed") {
		t.Error("ProbeFailed allowed on WorkSoftwareInstalled")
	}
}

func TestSoftwareScriptSHA256(t *testing.T) {
	// printf 'true\n' | sha256sum
	if got := resources.SoftwareScriptSHA256("true\n"); got != "a17fcf0a2f50e2d495e4f90ce263410edc183add6c62699a2facbccf60410f74" {
		t.Fatalf("digest %s", got)
	}
}

// Spec bytes with <, > and & survive being put into an envelope and parsed
// by the agent (02 §1.2). json.Marshal would have escaped them.
func TestEnvelopeKeepsSpecBytes(t *testing.T) {
	s := fixture.TenantSpec()
	s.Work.Software = fixture.SoftwareItems()
	s.Work.Software[0].Script = "set -eu\n[ -x /bin/sh ] && echo ok >/dev/null 2>&1 <&-\n"
	spec, _ := resources.EncodeSpec(s)
	if !strings.Contains(string(spec), "&&") || !strings.Contains(string(spec), ">/dev/null") {
		t.Fatalf("canonical spec escaped: %s", spec)
	}
	env := tenantEnvelope(t, s)
	if !strings.Contains(string(env), string(spec)) {
		t.Fatal("envelope does not carry the spec bytes verbatim")
	}
	p, err := resources.ParseEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	if p.SpecDigest != resources.Digest(spec) {
		t.Fatal("digest over the parsed spec differs from the digest of the sent bytes")
	}
	// What json.Marshal would have sent is rejected, which is why it is not
	// used.
	bad, _ := json.Marshal(resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindTenant,
		Metadata: resources.Metadata{Name: fixture.TenantID, Host: fixture.Node, Generation: 1}, Spec: spec})
	if _, err := resources.ParseEnvelope(bad); err == nil {
		t.Fatal("an HTML-escaped spec was accepted")
	}
}
