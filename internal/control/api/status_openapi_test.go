package api

import (
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The status schemas of api/public/openapi.yaml have the same property
// names as the structs the agents report (internal/resources/status.go).
// The web admin's types and fixtures come from that file (11 §8.2), so a
// field added to a struct and not to the file fails here, not in a page.
// CapacityUsage is the scheduler's, in the host's capacity.
func TestStatusSchemasMatchStructs(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]schemaNode `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(apidoc.Public, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc.Components.Schemas

	pairs := map[string]any{
		"Condition":          resources.Condition{},
		"LastAction":         resources.LastAction{},
		"CommonStatus":       resources.CommonStatus{},
		"BlockedInfo":        resources.BlockedInfo{},
		"FailedInfo":         resources.FailedInfo{},
		"WaitingTask":        resources.WaitingTask{},
		"WaitingInfo":        resources.WaitingInfo{},
		"GatewayStatus":      resources.GatewayStatus{},
		"WorkStatus":         resources.WorkStatus{},
		"SoftwareProgress":   resources.SoftwareProgress{},
		"TenantStatus":       resources.TenantStatus{},
		"FirewallTxInfo":     resources.FirewallTxInfo{},
		"FirewallTxOutcome":  resources.FirewallTxOutcome{},
		"FirewallStatus":     resources.FirewallStatus{},
		"AgentFailure":       resources.AgentFailure{},
		"AgentStatus":        resources.AgentStatus{},
		"BootStatus":         resources.BootStatus{},
		"PausedStatus":       resources.PausedStatus{},
		"DeleteQuota":        resources.DeleteQuota{},
		"CapacityReport":     resources.CapacityReport{},
		"HostConfigStatus":   resources.HostConfigStatus{},
		"VersionedSum":       resources.VersionedSum{},
		"TemplateManifest":   resources.TemplateManifest{},
		"TemplateStatus":     resources.TemplateStatus{},
		"AccessPointVM":      resources.AccessPointVM{},
		"AccessForward":      resources.AccessForward{},
		"RelayCheck":         resources.RelayCheck{},
		"AccessAccountState": resources.AccessAccountState{},
		"AccessPointStatus":  resources.AccessPointStatus{},
		"CapacityUsage":      scheduler.Usage{},
		// Not a status: the tenant detail's services (03 §4.6).
		"TenantServices":        tenants.ServicesView{},
		"TenantServicesBlocked": tenants.ServicesBlocked{},
		"TenantServicePort":     tenants.ServicePortView{},
		// The user portal's side (03 §4.13).
		"PortalUserRef":    tenants.OwnerRef{},
		"PortalUser":       userRow{},
		"Term":             pg.Term{},
		"TenantOwnership":  tenants.OwnershipView{},
		"OwnershipCleanup": tenants.Cleanup{},
		"Announcement":     announcementRow{},
	}
	for name, v := range pairs {
		s, ok := schemas[name]
		if !ok {
			t.Errorf("%s: no schema", name)
			continue
		}
		got := s.props(schemas)
		want := jsonFields(reflect.TypeOf(v))
		if !slices.Equal(got, want) {
			t.Errorf("%s: schema has %v, struct has %v", name, got, want)
		}
	}
	// Nested inline objects are checked one level down.
	capacity := schemas["CapacityReport"].Properties
	for prop, typ := range map[string]reflect.Type{
		"cpu":    reflect.TypeOf(resources.CapacityCPU{}),
		"memory": reflect.TypeOf(resources.CapacityMemory{}),
	} {
		n := capacity[prop]
		if got, want := n.props(schemas), jsonFields(typ); !slices.Equal(got, want) {
			t.Errorf("CapacityReport.%s: schema has %v, struct has %v", prop, got, want)
		}
	}
	storage := capacity["storage"].AdditionalProperties
	if storage == nil {
		t.Fatal("CapacityReport.storage: no additionalProperties")
	}
	if got, want := storage.props(schemas), jsonFields(reflect.TypeOf(resources.CapacityStorage{})); !slices.Equal(got, want) {
		t.Errorf("CapacityReport.storage: schema has %v, struct has %v", got, want)
	}
}

type schemaNode struct {
	Ref                  string                `yaml:"$ref"`
	AllOf                []schemaNode          `yaml:"allOf"`
	Properties           map[string]schemaNode `yaml:"properties"`
	AdditionalProperties *schemaNode           `yaml:"additionalProperties"`
}

// UnmarshalYAML accepts additionalProperties: true as no schema.
func (n *schemaNode) UnmarshalYAML(v *yaml.Node) error {
	if v.Kind == yaml.ScalarNode {
		return nil
	}
	type plain schemaNode
	return v.Decode((*plain)(n))
}

// props is the sorted property names, following allOf and $ref.
func (n schemaNode) props(all map[string]schemaNode) []string {
	var out []string
	if n.Ref != "" {
		out = append(out, all[strings.TrimPrefix(n.Ref, "#/components/schemas/")].props(all)...)
	}
	for _, p := range n.AllOf {
		out = append(out, p.props(all)...)
	}
	for k := range n.Properties {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// jsonFields is the sorted JSON names of a struct's fields, embedded
// structs flattened as encoding/json does.
func jsonFields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" || !f.IsExported() {
			continue
		}
		if f.Anonymous && tag == "" {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}
