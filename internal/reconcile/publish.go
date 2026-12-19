package reconcile

import (
	"bytes"
	"encoding/json"
	"errors"

	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// CheckConditions, when set, sees every condition about to be published.
// Only test binaries set it (test/reasons), to fail on a reason code that
// is not in the tables of 02 §7; it is nil in the agent.
var CheckConditions func(kind, name string, c resources.Condition)

// Publish writes a resource status. The body is canonical JSON with
// lastAction filled from the actions table, so the controller and the
// action runner always produce identical bytes for identical content and
// the status sequence only moves on real change (05 §3.2, 03 §2.5).
func Publish(tx *sqlite.Tx, kind, name string, observedGeneration int64, phase string, status any) (bool, error) {
	b, err := json.Marshal(status)
	if err != nil {
		return false, err
	}
	if f := CheckConditions; f != nil && len(resources.ConditionsFor(kind)) > 0 {
		var v struct {
			Conditions []resources.Condition `json:"conditions"`
		}
		if json.Unmarshal(b, &v) == nil {
			for _, c := range v.Conditions {
				f(kind, name, c)
			}
		}
	}
	m, err := decodeObject(b)
	if err != nil {
		return false, err
	}
	if err := setLastAction(tx, m, kind, name); err != nil {
		return false, err
	}
	canon, err := resources.Canonicalize(m)
	if err != nil {
		return false, err
	}
	wrote, _, err := tx.WriteStatus(kind, name, observedGeneration, phase, canon)
	return wrote, err
}

// RepublishLastAction refreshes lastAction in an existing status row.
func RepublishLastAction(tx *sqlite.Tx, kind, name string) error {
	st, err := tx.GetStatus(kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	m, err := decodeObject(st.Body)
	if err != nil {
		return err
	}
	if err := setLastAction(tx, m, kind, name); err != nil {
		return err
	}
	canon, err := resources.Canonicalize(m)
	if err != nil {
		return err
	}
	_, _, err = tx.WriteStatus(kind, name, st.ObservedGeneration, st.Phase, canon)
	return err
}

func decodeObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func setLastAction(tx *sqlite.Tx, m map[string]any, kind, name string) error {
	acts, err := tx.ListActions("", name)
	if err != nil {
		return err
	}
	var last *sqlite.ActionRow
	for i := range acts {
		if acts[i].TargetKind == kind {
			last = &acts[i]
		}
	}
	if last == nil {
		delete(m, "lastAction")
		return nil
	}
	m["lastAction"] = map[string]any{"id": last.ID, "kind": last.Kind, "state": last.State}
	return nil
}
