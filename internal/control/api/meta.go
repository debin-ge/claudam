package api

import (
	"net/http"

	"claudam/internal/control/enroll"
	"claudam/internal/control/proxies"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

// MetaCondition is one condition type of a kind (02 §7).
type MetaCondition struct {
	Type    string   `json:"type"`
	Class   string   `json:"class"`
	Reasons []string `json:"reasons"`
}

// MetaKind is the table of one resource kind.
type MetaKind struct {
	// Phases are the kind's status.phase values; ControlPhases the phases
	// the tenant and host lists report (03 §4.9).
	Phases         []string        `json:"phases"`
	ControlPhases  []string        `json:"controlPhases,omitempty"`
	Conditions     []MetaCondition `json:"conditions"`
	BlockedReasons []string        `json:"blockedReasons"`
}

// Meta is GET /api/v1/meta: the tables of 02 the web admin shows, taken
// from internal/resources so the frontend keeps no copy (03 §4.9). It is
// fixed for a program version.
type Meta struct {
	Resources          map[string]MetaKind `json:"resources"`
	GenericStepReasons []string            `json:"genericStepReasons"`
	Events             map[string]string   `json:"events"`
	ProxyStates        []string            `json:"proxyStates"`
}

// metaKinds are the four kinds of 03 §4.9.
var metaKinds = []string{resources.KindHostConfig, resources.KindTenant, resources.KindTemplate, resources.KindAccessPoint}

// BuildMeta assembles the tables.
func BuildMeta() Meta {
	m := Meta{Resources: map[string]MetaKind{}, GenericStepReasons: nonNil(resources.GenericStepReasons),
		Events: map[string]string{}, ProxyStates: nonNil(proxies.States)}
	for _, kind := range metaKinds {
		k := MetaKind{Phases: nonNil(resources.PhasesFor(kind)), Conditions: []MetaCondition{}, BlockedReasons: []string{}}
		for _, c := range resources.ConditionsFor(kind) {
			k.Conditions = append(k.Conditions, MetaCondition{Type: c.Type, Class: c.Class, Reasons: nonNil(c.Reasons)})
		}
		switch kind {
		case resources.KindTenant:
			k.BlockedReasons = nonNil(resources.BlockedReasons)
			k.ControlPhases = nonNil(tenants.Phases)
		case resources.KindAccessPoint:
			k.BlockedReasons = nonNil(resources.AccessPointBlockedReasons)
		case resources.KindHostConfig:
			k.ControlPhases = append([]string{enroll.PhaseRegistered, enroll.PhaseEnrolling, enroll.PhaseEnrollFailed}, resources.HostConfigPhases...)
		}
		m.Resources[kind] = k
	}
	for code, level := range resources.EventLevels {
		m.Events[code] = level
	}
	return m
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return append([]string(nil), s...)
}

func (s *Server) getMeta(w http.ResponseWriter, r *http.Request) error {
	return OK(w, BuildMeta())
}
