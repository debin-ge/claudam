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
	"slices"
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
	Requires       []string // items that must come before it in a list; never nil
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
	Requires       []string  `json:"requires"`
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
	v := View{Name: it.Name, Revision: it.Revision, Description: it.Description, Requires: it.Requires, Verify: it.Verify,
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

const itemCols = `name, revision, description, requires, script, verify, timeout_seconds, created_at, updated_at`

func scanItem(r pgx.Row) (Item, error) {
	var it Item
	err := r.Scan(it.dest()...)
	return it, err
}

// dest is where the columns of itemCols go, in their order.
func (it *Item) dest() []any {
	return []any{&it.Name, &it.Revision, &it.Description, &it.Requires, &it.Script, &it.Verify, &it.TimeoutSeconds, &it.CreatedAt, &it.UpdatedAt}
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
		if err := rows.Scan(append(it.dest(), &n)...); err != nil {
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
		Scan(append(it.dest(), &n)...)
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
// default; the description and the required items are replaced like
// everything else.
type Input struct {
	Description    string
	Requires       []string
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
	Described Change = "Described" // only the description or the required items changed
	Unchanged Change = "Unchanged" // nothing to do
)

// Validate checks an item before it is stored: the name, the fields of
// 02 §4.3, the description, the names it requires, and the secret patterns
// (03 §4.10). The error is SchemaInvalidValue with details.field and never
// repeats the text. Whether the required items exist is for Put.
func Validate(name string, in Input) (Item, error) {
	it := Item{Name: name, Revision: 1, Description: in.Description, Requires: append([]string{}, in.Requires...),
		Script: in.Script, Verify: in.Verify, TimeoutSeconds: resources.SoftwareTimeoutDefaultSeconds}
	if in.TimeoutSeconds != nil {
		it.TimeoutSeconds = *in.TimeoutSeconds
	}
	if err := resources.ValidateSoftwareItem("", it.Declared()); err != nil {
		return it, err
	}
	if err := validDescription(it.Description); err != nil {
		return it, err
	}
	if err := validRequires(name, it.Requires); err != nil {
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

func badRequires(format string, args ...any) *resources.Error {
	return resources.Errf(resources.CodeSchemaInvalidValue, "requires: "+format, args...).WithDetail("field", "requires")
}

// validRequires checks the required names on their own: well formed, no
// repeats, not the item itself, few enough to fit in a list with it.
func validRequires(name string, names []string) error {
	if len(names) >= resources.SoftwareMaxItems {
		return badRequires("must have at most %d items, got %d", resources.SoftwareMaxItems-1, len(names))
	}
	seen := map[string]bool{}
	for _, n := range names {
		switch {
		case !resources.ValidSoftwareName(n):
			return badRequires("every name must be 1 to %d lowercase letters, digits or hyphens, starting with a letter", resources.SoftwareNameMaxLen)
		case n == name:
			return badRequires("%q must not require itself", n)
		case seen[n]:
			return badRequires("%q appears more than once", n)
		}
		seen[n] = true
	}
	return nil
}

// lockItems lets one transaction at a time change the items: whether a
// required item exists and whether the requirements run in a circle
// depends on all of them (05 §2.3).
func lockItems(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('software_items'))`)
	return err
}

// requirements reads what every item requires.
func requirements(ctx context.Context, q Querier) (map[string][]string, error) {
	rows, err := q.Query(ctx, `SELECT name, requires FROM software_items ORDER BY name`)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var name string
	var requires []string
	_, err = pgx.ForEachRow(rows, []any{&name, &requires}, func() error {
		out[name] = slices.Clone(requires)
		return nil
	})
	return out, err
}

// checkRequires checks what an item requires against the other items: they
// exist, and none of them comes back to it.
func checkRequires(all map[string][]string, name string, names []string) error {
	unknown := []string{}
	for _, n := range names {
		if _, ok := all[n]; !ok {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return badRequires("no install item named %s", strings.Join(unknown, ", ")).WithDetail("unknown", unknown)
	}
	seen := map[string]bool{}
	// back finds a way from n to the item, n first.
	var back func(n string) []string
	back = func(n string) []string {
		if n == name {
			return []string{n}
		}
		if seen[n] {
			return nil
		}
		seen[n] = true
		for _, next := range all[n] {
			if way := back(next); way != nil {
				return append([]string{n}, way...)
			}
		}
		return nil
	}
	for _, n := range names {
		if way := back(n); way != nil {
			cycle := append([]string{name}, way...)
			return badRequires("the items require each other: %s", strings.Join(cycle, " -> ")).WithDetail("cycle", cycle)
		}
	}
	return nil
}

// Put creates or replaces an item (03 §4.10). A new item takes the next
// revision its name has used (1 the first time); a change of script,
// verify or timeout takes the next one; the description and the required
// items alone keep it: neither is in a declaration.
func Put(ctx context.Context, tx pgx.Tx, name string, in Input) (Item, Change, error) {
	want, err := Validate(name, in)
	if err != nil {
		return want, "", err
	}
	if err := lockItems(ctx, tx); err != nil {
		return want, "", err
	}
	all, err := requirements(ctx, tx)
	if err != nil {
		return want, "", err
	}
	if err := checkRequires(all, name, want.Requires); err != nil {
		return want, "", err
	}
	cur, err := scanItem(tx.QueryRow(ctx, `SELECT `+itemCols+` FROM software_items WHERE name = $1 FOR UPDATE`, name))
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return want, "", err
	}
	if exists && cur.Script == want.Script && cur.Verify == want.Verify && cur.TimeoutSeconds == want.TimeoutSeconds {
		if cur.Description == want.Description && slices.Equal(cur.Requires, want.Requires) {
			return cur, Unchanged, nil
		}
		out, err := scanItem(tx.QueryRow(ctx, `UPDATE software_items SET description = $2, requires = $3, updated_at = now() WHERE name = $1
			RETURNING `+itemCols, name, want.Description, want.Requires))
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
		out, err := scanItem(tx.QueryRow(ctx, `UPDATE software_items SET revision = $2, description = $3, requires = $4, script = $5, verify = $6,
			timeout_seconds = $7, updated_at = now() WHERE name = $1 RETURNING `+itemCols,
			name, rev, want.Description, want.Requires, want.Script, want.Verify, want.TimeoutSeconds))
		return out, Revised, err
	}
	out, err := scanItem(tx.QueryRow(ctx, `INSERT INTO software_items (name, revision, description, requires, script, verify, timeout_seconds)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+itemCols,
		name, rev, want.Description, want.Requires, want.Script, want.Verify, want.TimeoutSeconds))
	return out, Created, err
}

// ReasonRequiredByOthers is details.reason when an item is not deleted
// because others require it (02 §7.4).
const ReasonRequiredByOthers = "RequiredByOthers"

// Delete removes an item; its revision count stays. It reports the
// deleted row (false if there was none). An item others require stays:
// Conflict with their names in details.requiredBy.
func Delete(ctx context.Context, tx pgx.Tx, name string) (Item, bool, error) {
	if err := lockItems(ctx, tx); err != nil {
		return Item{}, false, err
	}
	all, err := requirements(ctx, tx)
	if err != nil {
		return Item{}, false, err
	}
	by := []string{}
	for n, requires := range all {
		if slices.Contains(requires, name) {
			by = append(by, n)
		}
	}
	if len(by) > 0 {
		slices.Sort(by)
		return Item{}, false, resources.Errf(resources.CodeConflict, "%s is required by %s; change them first", name, strings.Join(by, ", ")).
			WithDetail("reason", ReasonRequiredByOthers).WithDetail("requiredBy", by)
	}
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
// the list as a declaration will carry it (02 §4.3), every item after the
// ones it requires. Names without an item are listed in details.unknown; an
// item whose required items are missing or behind it is details.item, with
// their names in details.requires (03 §4.10). An empty list resolves to
// nil: a declaration without install items leaves the field out.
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
	for i, n := range names {
		late := []string{}
		for _, first := range byName[n].Requires {
			if !slices.Contains(names[:i], first) {
				late = append(late, first)
			}
		}
		if len(late) > 0 {
			return nil, resources.Errf(resources.CodeSchemaInvalidValue, "%s: %s needs %s in front of it", field, n, strings.Join(late, ", ")).
				WithDetail("field", field).WithDetail("item", n).WithDetail("requires", late)
		}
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
