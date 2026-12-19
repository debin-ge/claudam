// Package software keeps the install items (03 §4.10, 05 §2.3): what the
// agent installs in a work VM before delivery. Items live only in the
// control plane; a tenant's chosen names are copied into its declaration,
// with the scripts, when it is scheduled, patched or reset (05 §2.6).
package software

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/resources"
)

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Item is one row of software_items.
type Item struct {
	Name           string
	Revision       int64
	Description    string
	Script         string
	Verify         string
	TimeoutSeconds int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// View is an item as the API shows it (03 §4.10). Script is set only for
// the single-item read.
type View struct {
	Name           string    `json:"name"`
	Revision       int64     `json:"revision"`
	Description    string    `json:"description"`
	Verify         string    `json:"verify"`
	TimeoutSeconds int       `json:"timeoutSeconds"`
	ScriptSHA256   string    `json:"scriptSha256"`
	ScriptBytes    int       `json:"scriptBytes"`
	UsedBy         int       `json:"usedBy"`
	UpdatedAt      time.Time `json:"updatedAt"`
	Script         *string   `json:"script,omitempty"`
}

// View renders it with usedBy; withScript adds the script.
func (it Item) View(usedBy int, withScript bool) View {
	v := View{Name: it.Name, Revision: it.Revision, Description: it.Description, Verify: it.Verify,
		TimeoutSeconds: it.TimeoutSeconds, ScriptSHA256: resources.SoftwareScriptSHA256(it.Script),
		ScriptBytes: len(it.Script), UsedBy: usedBy, UpdatedAt: it.UpdatedAt}
	if withScript {
		s := it.Script
		v.Script = &s
	}
	return v
}

// Declared is what a declaration carries of it (02 §4.3).
func (it Item) Declared() resources.SoftwareItem {
	return resources.SoftwareItem{Name: it.Name, Revision: it.Revision, Script: it.Script, Verify: it.Verify,
		TimeoutSeconds: it.TimeoutSeconds}
}

const itemCols = `name, revision, description, script, verify, timeout_seconds, created_at, updated_at`

func scanItem(r pgx.Row) (Item, error) {
	var it Item
	err := r.Scan(&it.Name, &it.Revision, &it.Description, &it.Script, &it.Verify, &it.TimeoutSeconds, &it.CreatedAt, &it.UpdatedAt)
	return it, err
}

// usedBy counts the tenants not purged that chose the item.
const usedBy = `(SELECT count(*) FROM tenants t WHERE t.purged_at IS NULL AND t.software @> jsonb_build_array(s.name))`

// List returns every item by name, with usedBy.
func List(ctx context.Context, q Querier) ([]View, error) {
	rows, err := q.Query(ctx, `SELECT `+prefixed("s.", itemCols)+`, `+usedBy+` FROM software_items s ORDER BY s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []View{}
	for rows.Next() {
		var it Item
		var n int
		if err := rows.Scan(&it.Name, &it.Revision, &it.Description, &it.Script, &it.Verify, &it.TimeoutSeconds,
			&it.CreatedAt, &it.UpdatedAt, &n); err != nil {
			return nil, err
		}
		out = append(out, it.View(n, false))
	}
	return out, rows.Err()
}

// ErrNotFound means there is no item of that name.
var ErrNotFound = errors.New("no such install item")

// Get reads one item with usedBy.
func Get(ctx context.Context, q Querier, name string) (Item, int, error) {
	var it Item
	var n int
	err := q.QueryRow(ctx, `SELECT `+prefixed("s.", itemCols)+`, `+usedBy+` FROM software_items s WHERE s.name = $1`, name).
		Scan(&it.Name, &it.Revision, &it.Description, &it.Script, &it.Verify, &it.TimeoutSeconds, &it.CreatedAt, &it.UpdatedAt, &n)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, 0, ErrNotFound
	}
	return it, n, err
}

func prefixed(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

// Input is PUT /api/v1/software/{name}. A nil TimeoutSeconds is the
// default; the description is replaced like everything else.
type Input struct {
	Description    string
	Script         string
	Verify         string
	TimeoutSeconds *int
}

// Change is what a Put did.
type Change string

// Results of Put.
const (
	Created   Change = "Created"
	Revised   Change = "Revised"   // script, verify or timeout changed: a new revision
	Described Change = "Described" // only the description changed
	Unchanged Change = "Unchanged" // nothing to do
)

// Validate checks an item before it is stored: the name, the fields of
// 02 §4.3, the description, and the secret patterns (03 §4.10). The error
// is SchemaInvalidValue with details.field and never repeats the text.
func Validate(name string, in Input) (Item, error) {
	it := Item{Name: name, Revision: 1, Description: in.Description, Script: in.Script, Verify: in.Verify,
		TimeoutSeconds: resources.SoftwareTimeoutDefaultSeconds}
	if in.TimeoutSeconds != nil {
		it.TimeoutSeconds = *in.TimeoutSeconds
	}
	if err := resources.ValidateSoftwareItem("", it.Declared()); err != nil {
		return it, err
	}
	if err := validDescription(it.Description); err != nil {
		return it, err
	}
	for _, f := range []struct{ field, text string }{{"script", it.Script}, {"verify", it.Verify}} {
		if p := SecretPattern(f.text); p != "" {
			return it, resources.Errf(resources.CodeSchemaInvalidValue,
				"%s: looks like it holds a secret (%s); install items must not carry secrets", f.field, p).
				WithDetail("field", f.field).WithDetail("pattern", p)
		}
	}
	return it, nil
}

func validDescription(s string) error {
	bad := func(format string, args ...any) error {
		return resources.Errf(resources.CodeSchemaInvalidValue, "description: "+format, args...).WithDetail("field", "description")
	}
	if len(s) > resources.SoftwareDescriptionMaxBytes {
		return bad("must be at most %d bytes, got %d", resources.SoftwareDescriptionMaxBytes, len(s))
	}
	if !utf8.ValidString(s) {
		return bad("must be UTF-8")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return bad("must not contain control characters")
		}
	}
	return nil
}

// Put creates or replaces an item (03 §4.10). A new item takes the next
// revision its name has used (1 the first time); a change of script,
// verify or timeout takes the next one; a description alone keeps it.
// Writers of one name are serialized for the transaction.
func Put(ctx context.Context, tx pgx.Tx, name string, in Input) (Item, Change, error) {
	want, err := Validate(name, in)
	if err != nil {
		return want, "", err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('software_items/' || $1))`, name); err != nil {
		return want, "", err
	}
	cur, err := scanItem(tx.QueryRow(ctx, `SELECT `+itemCols+` FROM software_items WHERE name = $1 FOR UPDATE`, name))
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return want, "", err
	}
	if exists && cur.Script == want.Script && cur.Verify == want.Verify && cur.TimeoutSeconds == want.TimeoutSeconds {
		if cur.Description == want.Description {
			return cur, Unchanged, nil
		}
		out, err := scanItem(tx.QueryRow(ctx, `UPDATE software_items SET description = $2, updated_at = now() WHERE name = $1
			RETURNING `+itemCols, name, want.Description))
		return out, Described, err
	}
	// The next revision of this name, kept across deletes.
	var rev int64
	if err := tx.QueryRow(ctx, `INSERT INTO software_revisions (name, last_revision) VALUES ($1, 1)
		ON CONFLICT (name) DO UPDATE SET last_revision = software_revisions.last_revision + 1
		RETURNING last_revision`, name).Scan(&rev); err != nil {
		return want, "", err
	}
	if exists {
		out, err := scanItem(tx.QueryRow(ctx, `UPDATE software_items SET revision = $2, description = $3, script = $4, verify = $5,
			timeout_seconds = $6, updated_at = now() WHERE name = $1 RETURNING `+itemCols,
			name, rev, want.Description, want.Script, want.Verify, want.TimeoutSeconds))
		return out, Revised, err
	}
	out, err := scanItem(tx.QueryRow(ctx, `INSERT INTO software_items (name, revision, description, script, verify, timeout_seconds)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+itemCols,
		name, rev, want.Description, want.Script, want.Verify, want.TimeoutSeconds))
	return out, Created, err
}

// Delete removes an item; its revision count stays. It reports the
// deleted row (false if there was none).
func Delete(ctx context.Context, tx pgx.Tx, name string) (Item, bool, error) {
	it, err := scanItem(tx.QueryRow(ctx, `DELETE FROM software_items WHERE name = $1 RETURNING `+itemCols, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return it, false, nil
	}
	return it, err == nil, err
}

// CheckNames checks a requested list on its own (03 §4.6): names well
// formed, no repeats, at most 16. Field is the request field.
func CheckNames(field string, names []string) error {
	if len(names) > resources.SoftwareMaxItems {
		return resources.Errf(resources.CodeSchemaInvalidValue, "%s: must have at most %d items, got %d", field,
			resources.SoftwareMaxItems, len(names)).WithDetail("field", field)
	}
	seen := map[string]bool{}
	for i, n := range names {
		f := fmt.Sprintf("%s[%d]", field, i)
		if !resources.ValidSoftwareName(n) {
			return resources.Errf(resources.CodeSchemaInvalidValue, "%s: must be 1 to %d lowercase letters, digits or hyphens, starting with a letter",
				f, resources.SoftwareNameMaxLen).WithDetail("field", f)
		}
		if seen[n] {
			return resources.Errf(resources.CodeSchemaInvalidValue, "%s: %q appears more than once", f, n).WithDetail("field", f)
		}
		seen[n] = true
	}
	return nil
}

// Existing splits names into those that name an item now and those that
// do not, both in their order (03 §3.2: scheduling skips deleted items).
func Existing(ctx context.Context, q Querier, names []string) (kept, deleted []string, err error) {
	if len(names) == 0 {
		return nil, nil, nil
	}
	rows, err := q.Query(ctx, `SELECT name FROM software_items WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	have := map[string]bool{}
	for _, n := range found {
		have[n] = true
	}
	for _, n := range names {
		if have[n] {
			kept = append(kept, n)
		} else {
			deleted = append(deleted, n)
		}
	}
	return kept, deleted, nil
}

// Resolve reads the current content of names, in their order, and checks
// the list as a declaration will carry it (02 §4.3). Names without an
// item are listed in details.unknown. An empty list resolves to nil: a
// declaration without install items leaves the field out.
func Resolve(ctx context.Context, q Querier, field string, names []string) ([]resources.SoftwareItem, error) {
	if err := CheckNames(field, names); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `SELECT `+itemCols+` FROM software_items WHERE name = ANY($1)`, names)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) { return scanItem(r) })
	if err != nil {
		return nil, err
	}
	byName := map[string]Item{}
	for _, it := range found {
		byName[it.Name] = it
	}
	out := make([]resources.SoftwareItem, 0, len(names))
	unknown := []string{}
	for _, n := range names {
		it, ok := byName[n]
		if !ok {
			unknown = append(unknown, n)
			continue
		}
		out = append(out, it.Declared())
	}
	if len(unknown) > 0 {
		return nil, resources.Errf(resources.CodeSchemaInvalidValue, "%s: no install item named %s", field, strings.Join(unknown, ", ")).
			WithDetail("field", field).WithDetail("unknown", unknown)
	}
	if err := resources.ValidateSoftware(field, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Secret patterns (03 §4.10). A token prefix counts only at the start of
// a word: not after a letter, digit or underscore.
var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"PEMPrivateKey", regexp.MustCompile(`-----BEGIN ([A-Z0-9]+ )*PRIVATE KEY-----`)},
	{"AnthropicKey", regexp.MustCompile(`(^|[^A-Za-z0-9_])sk-ant-[A-Za-z0-9_-]`)},
	{"GitHubToken", regexp.MustCompile(`(^|[^A-Za-z0-9_])(ghp_|github_pat_)[A-Za-z0-9_-]`)},
	{"AWSAccessKeyID", regexp.MustCompile(`(^|[^A-Za-z0-9_])AKIA[0-9A-Z]{16}([^A-Za-z0-9_]|$)`)},
	{"SlackToken", regexp.MustCompile(`(^|[^A-Za-z0-9_])xox[bpas]-[A-Za-z0-9_-]`)},
}

// SecretPattern names the first secret pattern s matches, or "".
func SecretPattern(s string) string {
	for _, p := range secretPatterns {
		if p.re.MatchString(s) {
			return p.name
		}
	}
	return ""
}
