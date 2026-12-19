package resources

import (
	"slices"
	"sync"
)

// ExtraKind describes a resource kind registered at init time. Only test
// builds register one (the fake resource, build tag fakeresource); the
// program installed on a host knows exactly the three kinds of 02.
type ExtraKind struct {
	Name       string
	NameRe     func(string) bool
	Decode     func(spec []byte) (any, error) // strict decode + validation
	Steps      []StepInputs
	Mutability []FieldRule
	Conditions []CondDef
}

var (
	extraMu    sync.RWMutex
	extraKinds = map[string]ExtraKind{}
)

// RegisterKind adds an extra kind. It panics on duplicates.
func RegisterKind(k ExtraKind) {
	extraMu.Lock()
	defer extraMu.Unlock()
	if _, ok := extraKinds[k.Name]; ok || slices.Contains(Kinds, k.Name) {
		panic("resources: duplicate kind " + k.Name)
	}
	extraKinds[k.Name] = k
}

// Extra returns a registered extra kind.
func Extra(kind string) (ExtraKind, bool) {
	extraMu.RLock()
	defer extraMu.RUnlock()
	k, ok := extraKinds[kind]
	return k, ok
}

// AllKinds lists the built-in kinds followed by registered extra kinds.
func AllKinds() []string {
	extraMu.RLock()
	defer extraMu.RUnlock()
	out := append([]string(nil), Kinds...)
	for k := range extraKinds {
		out = append(out, k)
	}
	return out
}

// RegisterKindOnce registers k unless a kind with that name exists (tests
// that run several times in one process).
func RegisterKindOnce(k ExtraKind) {
	extraMu.Lock()
	_, ok := extraKinds[k.Name]
	extraMu.Unlock()
	if !ok {
		RegisterKind(k)
	}
}
