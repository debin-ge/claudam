package agent_test

import (
	"context"
	"errors"
	"testing"

	"claudam/internal/agent"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// TestDeleteResourceFinished checks the purge rule of 03 §2.2: a resource
// may be removed (leaving a tombstone) only in its final phase, and that
// includes a Deleted AccessPoint (R13 follow-up: the agent answered 409
// for it and the control plane retried forever).
func TestDeleteResourceFinished(t *testing.T) {
	cases := []struct {
		kind, name, phase string
		ok                bool
	}{
		{resources.KindAccessPoint, "ap-1", resources.TenantDeleted, true},
		{resources.KindAccessPoint, "ap-1", "Deleting", false},
		{resources.KindAccessPoint, "ap-1", "Ready", false},
		{resources.KindTenant, "Zk7mP2", resources.TenantDeleted, true},
		{resources.KindTenant, "Zk7mP2", resources.TenantDeleting, false},
		{resources.KindTemplate, "ap-2026.12.1", resources.TemplateRetired, true},
		{resources.KindTemplate, "ap-2026.12.1", "Ready", false},
	}
	for _, c := range cases {
		t.Run(c.kind+"/"+c.phase, func(t *testing.T) {
			ctx := context.Background()
			db := quotaDB(t)
			if err := db.Tx(ctx, func(tx *sqlite.Tx) error {
				if err := tx.PutResource(sqlite.Resource{Kind: c.kind, Name: c.name, Generation: 3, SpecBytes: []byte(`{}`), SpecDigest: "sha256:x"}); err != nil {
					return err
				}
				_, _, err := tx.WriteStatus(c.kind, c.name, 3, c.phase, []byte(`{}`))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			a := &agent.Agent{DB: db}
			err := a.DeleteResource(ctx, c.kind, c.name)
			if c.ok != (err == nil) {
				t.Fatalf("delete %s/%s in %s: %v", c.kind, c.name, c.phase, err)
			}
			if err := db.Tx(ctx, func(tx *sqlite.Tx) error {
				_, rerr := tx.GetResource(c.kind, c.name)
				tomb, terr := tx.GetTombstone(c.kind, c.name)
				if c.ok {
					if !errors.Is(rerr, sqlite.ErrNotFound) || terr != nil || tomb.LastGeneration != 3 {
						t.Fatalf("after delete: resource %v, tombstone %+v %v", rerr, tomb, terr)
					}
				} else if rerr != nil || !errors.Is(terr, sqlite.ErrNotFound) {
					t.Fatalf("refused delete changed state: resource %v, tombstone %v", rerr, terr)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
