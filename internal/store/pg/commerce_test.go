package pg_test

import (
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"testing"
)

func TestCommerceMigration(t *testing.T) {
	ctx := t.Context()
	url := pgtest.URL(t)
	db, err := pg.OpenAt(ctx, url, 21)
	if err != nil {
		t.Fatal(err)
	}
	addUser(t, db, "a", "a@example.com")
	_, err = db.Pool.Exec(ctx, `INSERT INTO tenants(id,phase,note,owner_user_id,owner_version,ownership_state) VALUES('leg001','Ready','legacy','a',1,'Assigned');
 INSERT INTO environment_requests(id,user_id,purpose,state,created_at,tenant_id) VALUES('pending','a','p','Pending',now(),NULL),('old','a','old','Approved',now(),'leg001')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err = pg.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		var safe bool
		err = db.Pool.QueryRow(ctx, `SELECT NOT (sales OR payments OR cleanup)
 AND NOT EXISTS(SELECT 1 FROM orders) AND NOT EXISTS(SELECT 1 FROM tenant_terms)
 AND EXISTS(SELECT 1 FROM tenants WHERE id='leg001' AND owner_user_id='a' AND phase='Ready')
 AND EXISTS(SELECT 1 FROM environment_requests WHERE id='old' AND state='Approved')
 AND EXISTS(SELECT 1 FROM environment_requests WHERE id='pending' AND state='ClosedByMigration' AND decided_by='system' AND decided_at IS NOT NULL)
 AND (SELECT count(*) FROM mail_outbox WHERE kind='RequestsClosed')=1 FROM commerce_settings`).Scan(&safe)
		db.Close()
		if err != nil || !safe {
			t.Fatal(safe, err)
		}
	}
}
