package resources_test

import (
	"slices"
	"testing"

	"claudam/internal/resources"
)

// Every phase the derivations can give is in the kind's list (the lists
// go to the web admin through GET /api/v1/meta), and every listed phase
// can be given.
func TestPhaseListsCoverDerivations(t *testing.T) {
	seen := map[string]map[string]bool{}
	add := func(kind, p string) {
		if seen[kind] == nil {
			seen[kind] = map[string]bool{}
		}
		seen[kind][p] = true
		if !slices.Contains(resources.PhasesFor(kind), p) {
			t.Errorf("%s phase %s not listed", kind, p)
		}
	}
	for m := 0; m < 1<<8; m++ {
		b := func(i int) bool { return m&(1<<i) != 0 }
		add(resources.KindTenant, resources.TenantPhase(resources.TenantPhaseInput{Absent: b(0), DeleteDone: b(1), Blocked: b(2), Failed: b(3),
			PrereqMissing: b(4), StepsIncomplete: b(5), HealthFalse: b(6), EverReady: b(7)}))
		add(resources.KindAccessPoint, resources.AccessPointPhase(resources.AccessPointPhaseInput{Absent: b(0), DeleteDone: b(1), Blocked: b(2),
			Failed: b(3), PrereqMissing: b(4), StepsIncomplete: b(5), HealthFalse: b(6), EverReady: b(7)}))
	}
	for _, kind := range []string{resources.KindTenant, resources.KindAccessPoint} {
		for _, p := range resources.PhasesFor(kind) {
			if !seen[kind][p] {
				t.Errorf("%s phase %s is never derived", kind, p)
			}
		}
	}
	for _, kind := range []string{resources.KindHostConfig, resources.KindTemplate} {
		if len(resources.PhasesFor(kind)) == 0 || len(resources.ConditionsFor(kind)) == 0 {
			t.Errorf("%s has no phases or conditions", kind)
		}
	}
	add(resources.KindTemplate, resources.TemplatePhase(resources.TemplatePhaseInput{Retired: true}))
	add(resources.KindTemplate, resources.TemplatePhase(resources.TemplatePhaseInput{Failed: true}))
	add(resources.KindTemplate, resources.TemplatePhase(resources.TemplatePhaseInput{PrereqMissing: true}))
	add(resources.KindHostConfig, resources.HostConfigPhase(resources.HostPhaseInput{Maintenance: true}))
	add(resources.KindHostConfig, resources.HostConfigPhase(resources.HostPhaseInput{Paused: true}))
}
