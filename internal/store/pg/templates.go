package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"claudam/internal/core"
	"claudam/internal/resources"
)

// ErrTemplateRangeFull is returned when a host's template VMIDs are used up.
var ErrTemplateRangeFull = errors.New("template VMID range exhausted")

// AllocateTemplate picks the next template name for role prefix ("gw" or
// "work") and month, and the next template VMID of the host (05 §2.3:
// never reused). Names are unique across hosts. It runs in tx and holds a
// transaction-scoped lock so concurrent allocations do not collide.
func AllocateTemplate(ctx context.Context, tx pgx.Tx, host string, hostNumber int, prefix string, year, month int) (string, int, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('claudam:template-allocation'))`); err != nil {
		return "", 0, err
	}
	stem := fmt.Sprintf("%s-%d.%d.", prefix, year, month)
	rows, err := tx.Query(ctx, `SELECT template_name FROM template_vmids WHERE template_name LIKE $1
		UNION SELECT name FROM resources WHERE kind = $2 AND name LIKE $1`, stem+"%", resources.KindTemplate)
	if err != nil {
		return "", 0, err
	}
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return "", 0, err
		}
		if k, err := strconv.Atoi(strings.TrimPrefix(name, stem)); err == nil && k > n {
			n = k
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", 0, err
	}
	name := stem + strconv.Itoa(n+1)

	lo, hi := core.TemplateVMIDRange(hostNumber)
	var last *int
	if err := tx.QueryRow(ctx, `SELECT max(vmid) FROM template_vmids WHERE host = $1`, host).Scan(&last); err != nil {
		return "", 0, err
	}
	vmid := lo
	if last != nil {
		vmid = *last + 1
	}
	if vmid > hi {
		return "", 0, ErrTemplateRangeFull
	}
	if _, err := tx.Exec(ctx, `INSERT INTO template_vmids (host, vmid, template_name) VALUES ($1, $2, $3)`, host, vmid, name); err != nil {
		return "", 0, err
	}
	return name, vmid, nil
}

// DefaultTemplates reads a host's default templates ("" when unset).
func (db *DB) DefaultTemplates(ctx context.Context, host string) (gateway, work string, err error) {
	var g, w *string
	err = db.Pool.QueryRow(ctx, `SELECT default_gateway_template, default_work_template FROM hosts WHERE name = $1`, host).Scan(&g, &w)
	if err != nil {
		return "", "", notFound(err)
	}
	if g != nil {
		gateway = *g
	}
	if w != nil {
		work = *w
	}
	return gateway, work, nil
}

// SetDefaultTemplates sets the templates new tenants of a host use.
func (db *DB) SetDefaultTemplates(ctx context.Context, host, gateway, work string) error {
	tag, err := db.Pool.Exec(ctx, `UPDATE hosts SET default_gateway_template = $2, default_work_template = $3, updated_at = now() WHERE name = $1`,
		host, gateway, work)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
