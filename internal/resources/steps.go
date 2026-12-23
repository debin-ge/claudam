package resources

import (
	"bytes"
	"encoding/json"
	"strings"
)

// StepInputs is one row of a step-input table (02 §5): which spec fields a
// step depends on and which steps are redone together with it.
type StepInputs struct {
	Step    string
	Inputs  []string // dotted paths into spec; a path names a leaf or a whole subtree
	Cascade []string
}

// TenantSteps is 02 §5 as data, in execution order.
var TenantSteps = []StepInputs{
	{CondAdmitted, nil, nil},
	{CondNetworkReady, []string{"network.vnet"}, nil},
	{CondGatewayCreated, []string{"gateway.vmid", "gateway.incarnation", "storage"},
		[]string{CondGatewayFirewalled, CondGatewayConfigured, CondProxyVerified}},
	{CondGatewayFirewalled, []string{"gateway.egressAddress", "gateway.proxy.address", "gateway.proxy.port", "gateway.proxy.udp", "gateway.relay", "gateway.services.ports"},
		[]string{CondGatewayConfigured, CondProxyVerified}},
	{CondGatewayConfigured, []string{"gateway.egressAddress", "gateway.innerAddress", "gateway.proxy", "gateway.limits", "gateway.relay", "gateway.dns", "gateway.services.ports", "work.address"},
		[]string{CondProxyVerified}},
	{CondProxyVerified, []string{"gateway.proxy.address", "gateway.proxy.port", "gateway.proxy.credentials"}, nil},
	{CondWorkCreated, []string{"work.vmid", "work.incarnation", "storage"},
		[]string{CondWorkBooted, CondWorkVerified, CondWorkSoftwareInstalled}},
	{CondWorkBooted, nil, []string{CondWorkVerified, CondWorkSoftwareInstalled}},
	{CondWorkVerified, nil, []string{CondWorkSoftwareInstalled}},
	// No inputs: work.software is create-only, so only provisioning and a
	// work VM reinstall (the cascades above) run this step (02 §4.3, §5).
	{CondWorkSoftwareInstalled, nil, nil},
}

// HostConfigSteps lists, per HostConfig section, the spec subtree it
// converges (02 §5, HostConfig rows). FirewallConfirmed is absent on
// purpose: firewall changes only happen through a transaction started by a
// FirewallApply action.
var HostConfigSteps = []StepInputs{
	{CondSSHHardened, []string{"ssh"}, nil},
	{CondKernelConfigured, []string{"kernel"}, nil},
	{CondServicesConfigured, []string{"services"}, nil},
	{CondLocalStorageReady, []string{"storage.local"}, nil},
	{CondDataDiskReady, []string{"storage.dataDisks"}, nil},
	{CondSDNReady, []string{"sdn"}, nil},
	{CondPoolsReady, []string{"pools"}, nil},
	// Added with the family migration (04 §15.4.3): the zone says the
	// family, so the step runs again exactly when the family changes.
	{CondObjectsMigrated, []string{"sdn.zone"}, nil},
}

// TemplateSteps: a Template spec is immutable but for state (02 §3.1), so
// each step's inputs are the whole spec without state; they never change
// for a given name.
var templateInputs = []string{"role", "vmid", "storage", "buildAddress", "image", "recipe", "sizes"}

var TemplateSteps = []StepInputs{
	{CondImageDownloaded, []string{"storage", "image"}, nil},
	{CondBuildVMCreated, templateInputs, nil},
	{CondInstalled, templateInputs, nil},
	{CondSealed, templateInputs, nil},
}

// AccessPointSteps is 02 §10.3 as data, in execution order. The host
// number, WAN bridge and public address that AccessPointFirewalled and
// AccessPointForwarded also use come from agent.yaml and never change on a
// host (invariant 2), so they are not spec inputs. accounts is in no step:
// accounts are aligned once the steps are done (04 §14.7).
var AccessPointSteps = []StepInputs{
	{CondAccessPointCreated, []string{"vmid", "incarnation", "storage"},
		[]string{CondAccessPointFirewalled, CondAccessPointConfigured}},
	{CondAccessPointFirewalled, []string{"address", "exposure.basePort"}, []string{CondAccessPointConfigured}},
	{CondAccessPointConfigured, []string{"address", "exposure.basePort"}, nil},
	{CondAccessPointForwarded, []string{"address", "exposure.basePort"}, nil},
}

// StepTable returns the step-input table for a kind.
func StepTable(kind string) []StepInputs {
	switch kind {
	case KindTenant:
		return TenantSteps
	case KindHostConfig:
		return HostConfigSteps
	case KindTemplate:
		return TemplateSteps
	case KindAccessPoint:
		return AccessPointSteps
	}
	if ek, ok := Extra(kind); ok {
		return ek.Steps
	}
	return nil
}

// InputsDigest computes the inputs digest of one step from canonical spec
// bytes. The digest is SHA-256 over the canonical JSON object mapping each
// input path to its value. A path absent from the spec does not take part,
// so adding a new optional input later does not change existing digests
// (02 §1.2). This function's output must never change across versions;
// see testdata/digests.
func InputsDigest(spec []byte, inputs []string) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(spec))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return "", Errf(CodeSchemaInvalidValue, "invalid spec JSON: %v", err)
	}
	obj := map[string]any{}
	for _, p := range inputs {
		if v, ok := lookup(root, p); ok {
			obj[p] = v
		}
	}
	b, err := Canonicalize(obj)
	if err != nil {
		return "", err
	}
	return Digest(b), nil
}

func lookup(root any, path string) (any, bool) {
	cur := root
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok || cur == nil {
			return nil, false
		}
	}
	return cur, true
}

// StepDigests computes the inputs digest of every step in a table.
func StepDigests(kind string, spec []byte) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range StepTable(kind) {
		d, err := InputsDigest(spec, s.Inputs)
		if err != nil {
			return nil, err
		}
		out[s.Step] = d
	}
	return out, nil
}

// StepsToRedo compares old step digests with those of a new spec and returns
// the set of steps to mark for redo, including cascades. Steps without a
// previous digest are not included (they have never been done).
func StepsToRedo(kind string, old map[string]string, newSpec []byte) (map[string]bool, error) {
	nd, err := StepDigests(kind, newSpec)
	if err != nil {
		return nil, err
	}
	redo := map[string]bool{}
	for _, s := range StepTable(kind) {
		od, had := old[s.Step]
		if !had || od == nd[s.Step] {
			continue
		}
		redo[s.Step] = true
		for _, c := range s.Cascade {
			redo[c] = true
		}
	}
	return redo, nil
}

// StepOrder returns the step names of a kind in order.
func StepOrder(kind string) []string {
	var out []string
	for _, s := range StepTable(kind) {
		out = append(out, s.Step)
	}
	return out
}
