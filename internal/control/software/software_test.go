package software_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/software"
	"claudam/internal/resources"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// Every pattern of 03 §4.10 is caught, at the start of the text, a line
// or after punctuation; the same letters inside a word are not.
func TestSecretPatterns(t *testing.T) {
	hit := map[string]string{
		"-----BEGIN PRIVATE KEY-----\nMIIE":         "PEMPrivateKey",
		"x\n-----BEGIN OPENSSH PRIVATE KEY-----":    "PEMPrivateKey",
		"-----BEGIN RSA PRIVATE KEY-----":           "PEMPrivateKey",
		"-----BEGIN ENCRYPTED PRIVATE KEY-----":     "PEMPrivateKey",
		"export KEY=sk-ant-api03-abc":               "AnthropicKey",
		"sk-ant-x":                                  "AnthropicKey",
		"curl -H 'x-api-key: sk-ant-zz' https://a":  "AnthropicKey",
		"git clone https://ghp_abc123@github.com/x": "GitHubToken",
		"T=github_pat_11AAA":                        "GitHubToken",
		"aws configure set id AKIAABCDEFGHIJKLMNOP": "AWSAccessKeyID",
		"AKIAABCDEFGHIJKLMNOP\n":                    "AWSAccessKeyID",
		"SLACK=xoxb-1234":                           "SlackToken",
		"xoxp-1 xoxa-2":                             "SlackToken",
		"echo \"xoxs-abc\"":                         "SlackToken",
	}
	for s, want := range hit {
		if got := software.SecretPattern(s); got != want {
			t.Errorf("%q: got %q want %q", s, got, want)
		}
	}
	miss := []string{
		"",
		"node --version && npm --version",
		"-----BEGIN PUBLIC KEY-----",
		"-----BEGIN CERTIFICATE-----",
		"mask-ant-thing",          // sk-ant- inside a word
		"sk-ant-",                 // the prefix alone
		"myghp_token",             // inside a word
		"AKIAABCDEFGHIJKLMNOPQ",   // 17 after AKIA
		"AKIAABCDEFGHIJKLMNO",     // 15 after AKIA
		"xoxz-1234",               // not a Slack prefix
		"apt-get install -y xoxb", // no dash and token after it
	}
	for _, s := range miss {
		if got := software.SecretPattern(s); got != "" {
			t.Errorf("%q: got %q", s, got)
		}
	}
	// The two shipped scripts pass.
	for _, f := range []string{"nodejs.sh", "meridian.sh"} {
		b, err := os.ReadFile("../../../docs/reference/install-lab/items/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if p := software.SecretPattern(string(b)); p != "" {
			t.Errorf("%s matches %s", f, p)
		}
	}
}

func field(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	e, ok := resources.AsError(err)
	if !ok || e.Code != resources.CodeSchemaInvalidValue {
		t.Fatalf("want SchemaInvalidValue, got %v", err)
	}
	f, _ := e.Details["field"].(string)
	return f, e.Details
}

// Validation: the 02 §4.3 fields, the description, the default timeout and
// the secret patterns; the error never repeats the text.
func TestValidate(t *testing.T) {
	ok := software.Input{Script: "echo hi\n", Verify: "true"}
	it, err := software.Validate("tool", ok)
	if err != nil || it.TimeoutSeconds != resources.SoftwareTimeoutDefaultSeconds {
		t.Fatalf("%v %+v", err, it)
	}
	zh := software.Input{Description: strings.Repeat("中", 66), Script: "x", Verify: "true"} // 198 bytes
	if _, err := software.Validate("tool", zh); err != nil {
		t.Fatalf("Chinese description: %v", err)
	}
	n := func(i int) *int { return &i }
	cases := []struct {
		name string
		in   software.Input
		want string
	}{
		{"Tool", ok, "name"},
		{"tool", software.Input{Script: "", Verify: "true"}, "script"},
		{"tool", software.Input{Script: "é", Verify: "true"}, "script"},
		{"tool", software.Input{Script: "x", Verify: "a\nb"}, "verify"},
		{"tool", software.Input{Script: "x", Verify: "true", TimeoutSeconds: n(59)}, "timeoutSeconds"},
		{"tool", software.Input{Script: "x", Verify: "true", TimeoutSeconds: n(1801)}, "timeoutSeconds"},
		{"tool", software.Input{Script: "x", Verify: "true", TimeoutSeconds: n(0)}, "timeoutSeconds"},
		{"tool", software.Input{Description: strings.Repeat("中", 67), Script: "x", Verify: "true"}, "description"},
		{"tool", software.Input{Description: "a\nb", Script: "x", Verify: "true"}, "description"},
		{"tool", software.Input{Description: "\xff", Script: "x", Verify: "true"}, "description"},
		{"tool", software.Input{Requires: []string{"Node"}, Script: "x", Verify: "true"}, "requires"},
		{"tool", software.Input{Requires: []string{"tool"}, Script: "x", Verify: "true"}, "requires"},
		{"tool", software.Input{Requires: []string{"a", "b", "a"}, Script: "x", Verify: "true"}, "requires"},
		{"tool", software.Input{Requires: strings.Split("a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p", ","), Script: "x", Verify: "true"}, "requires"},
	}
	for i, c := range cases {
		_, err := software.Validate(c.name, c.in)
		if f, _ := field(t, err); f != c.want {
			t.Errorf("case %d: field %q want %q (%v)", i, f, c.want, err)
		}
	}
	secret := "export T=sk-ant-api03-SECRETVALUE"
	_, err = software.Validate("tool", software.Input{Script: "set -eu\n" + secret + "\n", Verify: "true"})
	f, d := field(t, err)
	if f != "script" || d["pattern"] != "AnthropicKey" || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("%v %v", err, d)
	}
	_, err = software.Validate("tool", software.Input{Script: "x", Verify: "test -n ghp_SECRETVALUE"})
	f, d = field(t, err)
	if f != "verify" || d["pattern"] != "GitHubToken" || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("%v %v", err, d)
	}
}

func put(t *testing.T, e *ctltest.Env, name string, in software.Input) (software.Item, software.Change) {
	t.Helper()
	var it software.Item
	var ch software.Change
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		var err error
		it, ch, err = software.Put(e.Ctx, tx, name, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return it, ch
}

// Revisions (03 §4.10): 1 when new; up by one when script, verify or
// timeout change; the same with only the description; nothing for the
// same content; a deleted name comes back with the next revision.
func TestRevisions(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	base := software.Input{Description: "a", Script: "echo 1\n", Verify: "true"}
	it, ch := put(t, e, "tool", base)
	if ch != software.Created || it.Revision != 1 || it.TimeoutSeconds != 600 {
		t.Fatalf("%s %+v", ch, it)
	}
	if it, ch = put(t, e, "tool", base); ch != software.Unchanged || it.Revision != 1 {
		t.Fatalf("same: %s %+v", ch, it)
	}
	d := base
	d.Description = "b"
	if it, ch = put(t, e, "tool", d); ch != software.Described || it.Revision != 1 || it.Description != "b" {
		t.Fatalf("description: %s %+v", ch, it)
	}
	rev := int64(1)
	n := 900
	for _, in := range []software.Input{
		{Description: "b", Script: "echo 2\n", Verify: "true"},
		{Description: "b", Script: "echo 2\n", Verify: "true && true"},
		{Description: "b", Script: "echo 2\n", Verify: "true && true", TimeoutSeconds: &n},
	} {
		rev++
		if it, ch = put(t, e, "tool", in); ch != software.Revised || it.Revision != rev {
			t.Fatalf("revise to %d: %s %+v", rev, ch, it)
		}
	}
	// Leaving the timeout out is the default, a change from 900.
	if it, ch = put(t, e, "tool", software.Input{Description: "b", Script: "echo 2\n", Verify: "true && true"}); ch != software.Revised ||
		it.Revision != 5 || it.TimeoutSeconds != 600 {
		t.Fatalf("default timeout: %s %+v", ch, it)
	}
	err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		got, existed, err := software.Delete(e.Ctx, tx, "tool")
		if err != nil || !existed || got.Revision != 5 {
			t.Fatalf("delete %v %v %+v", err, existed, got)
		}
		_, existed, err = software.Delete(e.Ctx, tx, "tool")
		if err != nil || existed {
			t.Fatalf("second delete %v %v", err, existed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := software.Get(e.Ctx, e.DB.Pool, "tool"); err != software.ErrNotFound {
		t.Fatalf("get after delete: %v", err)
	}
	if it, ch = put(t, e, "tool", base); ch != software.Created || it.Revision != 6 {
		t.Fatalf("recreated: %s %+v", ch, it)
	}
}

// Two writers of a new name: one creates, the other revises or finds it
// unchanged; neither fails.
func TestConcurrentCreate(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	errc := make(chan error, 2)
	for i := range 2 {
		go func() {
			errc <- e.DB.Tx(context.Background(), func(tx pgx.Tx) error {
				_, _, err := software.Put(context.Background(), tx, "race", software.Input{Script: "echo " + string(rune('a'+i)), Verify: "true"})
				return err
			})
		}()
	}
	for range 2 {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
	it, _, err := software.Get(e.Ctx, e.DB.Pool, "race")
	if err != nil || it.Revision != 2 {
		t.Fatalf("%v %+v", err, it)
	}
}

// Resolve keeps the requested order, lists unknown names, and checks the
// list as a whole with the items' current content; an empty list is nil.
func TestResolve(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	got, err := software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"nodejs", "meridian"})
	if err != nil || len(got) != 2 || got[0].Name != "nodejs" || got[1].Name != "meridian" || got[0].TimeoutSeconds != 600 ||
		got[1].TimeoutSeconds != 900 || got[0].Revision != 1 || !strings.HasPrefix(got[0].Script, "set -eu\n") {
		t.Fatalf("%v %+v", err, got)
	}
	put(t, e, "alone", software.Input{Script: "x", Verify: "true"})
	if got, err := software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"nodejs", "alone", "meridian"}); err != nil || got[1].Name != "alone" {
		t.Fatalf("not next to each other: %v %+v", err, got)
	}
	if got, err := software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"nodejs", "alone"}); err != nil || got[1].Name != "alone" {
		t.Fatalf("the other way round than by name: %v %+v", err, got)
	}
	if got, err := software.Resolve(e.Ctx, e.DB.Pool, "software", []string{}); err != nil || got != nil {
		t.Fatalf("empty %v %v", err, got)
	}
	_, err = software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"nodejs", "nope", "gone"})
	f, d := field(t, err)
	if f != "software" || strings.Join(d["unknown"].([]string), ",") != "nope,gone" {
		t.Fatalf("unknown %v %v", err, d)
	}
	_, err = software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"nodejs", "nodejs"})
	if f, _ := field(t, err); f != "software[1]" {
		t.Fatalf("repeat %v", err)
	}
	_, err = software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"Bad"})
	if f, _ := field(t, err); f != "software[0]" {
		t.Fatalf("bad name %v", err)
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = "x" + string(rune('a'+i))
	}
	if _, err := software.Resolve(e.Ctx, e.DB.Pool, "software", many); err == nil {
		t.Fatal("17 accepted")
	}
	// Four items of 1800 s add up past 3600.
	n := 1800
	for _, name := range []string{"t1", "t2", "t3"} {
		put(t, e, name, software.Input{Script: "x", Verify: "true", TimeoutSeconds: &n})
	}
	_, err = software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"t1", "t2", "t3"})
	if f, _ := field(t, err); f != "software" {
		t.Fatalf("timeouts %v", err)
	}
}

// usedBy counts tenants not purged that chose the item.
func TestUsedBy(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO tenants (id, phase, software) VALUES
		('aaaaaa', 'Unschedulable', '["nodejs","meridian"]'), ('bbbbbb', 'Unschedulable', '["nodejs"]'),
		('cccccc', 'Purged', '["nodejs"]'), ('dddddd', 'Unschedulable', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET purged_at = now() WHERE id = 'cccccc'`); err != nil {
		t.Fatal(err)
	}
	list, err := software.List(e.Ctx, e.DB.Pool)
	if err != nil || len(list) != 2 || list[0].Name != "meridian" || list[1].Name != "nodejs" {
		t.Fatalf("%v %+v", err, list)
	}
	if list[0].UsedBy != 1 || list[1].UsedBy != 2 || list[0].Script != nil || list[1].ScriptBytes == 0 ||
		len(list[1].ScriptSHA256) != 64 {
		t.Fatalf("%+v", list)
	}
	it, n, err := software.Get(e.Ctx, e.DB.Pool, "nodejs")
	if err != nil || n != 2 || it.View(n, true).Script == nil {
		t.Fatalf("%v %d", err, n)
	}
}

func tryPut(e *ctltest.Env, name string, in software.Input) error {
	return e.DB.Tx(context.Background(), func(tx pgx.Tx) error {
		_, _, err := software.Put(context.Background(), tx, name, in)
		return err
	})
}

func tryDelete(e *ctltest.Env, name string) error {
	return e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, _, err := software.Delete(e.Ctx, tx, name)
		return err
	})
}

// An item that requires others is taken only after all of them, wherever
// they are; the refusal names the item and what is missing in front of it.
func TestResolveRequires(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	in := func(requires ...string) software.Input {
		return software.Input{Requires: requires, Script: "x", Verify: "true"}
	}
	put(t, e, "a", in())
	put(t, e, "b", in("a"))
	put(t, e, "c", in("nodejs", "b"))
	for _, c := range []struct{ list, item, late string }{
		{"meridian", "meridian", "nodejs"},
		{"meridian,nodejs", "meridian", "nodejs"},
		{"nodejs,meridian", "", ""},
		{"c", "c", "nodejs,b"},
		{"b,nodejs,c", "b", "a"},
		{"a,b,c", "c", "nodejs"},
		{"nodejs,c,a,b", "c", "b"},
		{"a,nodejs,b,meridian,c", "", ""},
		{"a", "", ""},
	} {
		got, err := software.Resolve(e.Ctx, e.DB.Pool, "software", strings.Split(c.list, ","))
		if c.item == "" {
			if err != nil || len(got) != strings.Count(c.list, ",")+1 {
				t.Errorf("%s: %v %v", c.list, err, got)
			}
			continue
		}
		f, d := field(t, err)
		if late, _ := d["requires"].([]string); f != "software" || d["item"] != c.item || strings.Join(late, ",") != c.late {
			t.Errorf("%s: %v %v", c.list, err, d)
		}
	}
	// A deleted item is the first thing said about a list.
	_, err := software.Resolve(e.Ctx, e.DB.Pool, "software", []string{"meridian", "gone"})
	if _, d := field(t, err); d["unknown"] == nil || d["item"] != nil {
		t.Errorf("%v %v", err, d)
	}
}

// What an item requires: kept as given and without a new revision, only
// items there are, never in a circle; an item others require is not deleted.
func TestRequires(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	in := func(requires ...string) software.Input {
		return software.Input{Requires: requires, Script: "x", Verify: "true"}
	}
	if it, ch := put(t, e, "a", in()); ch != software.Created || it.Requires == nil || len(it.Requires) != 0 {
		t.Fatalf("%s %+v", ch, it)
	}
	put(t, e, "b", in("a"))
	it, ch := put(t, e, "c", in("nodejs", "b"))
	if ch != software.Created || strings.Join(it.Requires, ",") != "nodejs,b" {
		t.Fatalf("%s %+v", ch, it)
	}
	if it, ch = put(t, e, "c", in("nodejs", "b")); ch != software.Unchanged || it.Revision != 1 {
		t.Fatalf("same: %s %+v", ch, it)
	}
	if it, ch = put(t, e, "c", in("b")); ch != software.Described || it.Revision != 1 || strings.Join(it.Requires, ",") != "b" {
		t.Fatalf("requires alone: %s %+v", ch, it)
	}
	changed := in("b", "nodejs")
	changed.Script = "y"
	if it, ch = put(t, e, "c", changed); ch != software.Revised || it.Revision != 2 || strings.Join(it.Requires, ",") != "b,nodejs" {
		t.Fatalf("with a new script: %s %+v", ch, it)
	}
	if got, _, err := software.Get(e.Ctx, e.DB.Pool, "c"); err != nil || strings.Join(got.View(0, false).Requires, ",") != "b,nodejs" {
		t.Fatalf("%v %+v", err, got)
	}

	f, d := field(t, tryPut(e, "d", in("a", "nope", "gone")))
	if f != "requires" || strings.Join(d["unknown"].([]string), ",") != "nope,gone" {
		t.Fatalf("unknown: %s %v", f, d)
	}
	for name, c := range map[string]struct{ requires, cycle string }{
		"a":      {"c", "a,c,b,a"},
		"b":      {"nodejs,c", "b,c,b"},
		"nodejs": {"c", "nodejs,c,nodejs"},
	} {
		f, d := field(t, tryPut(e, name, in(strings.Split(c.requires, ",")...)))
		if cycle, _ := d["cycle"].([]string); f != "requires" || strings.Join(cycle, ",") != c.cycle {
			t.Errorf("%s: %s %v", name, f, d)
		}
	}
	if got, _, err := software.Get(e.Ctx, e.DB.Pool, "a"); err != nil || len(got.Requires) != 0 {
		t.Fatalf("a refused change was kept: %v %+v", err, got)
	}

	put(t, e, "b2", in("a"))
	err := tryDelete(e, "a")
	re, ok := resources.AsError(err)
	if !ok || re.Code != resources.CodeConflict || re.Details["reason"] != software.ReasonRequiredByOthers ||
		strings.Join(re.Details["requiredBy"].([]string), ",") != "b,b2" {
		t.Fatalf("delete a required item: %v", err)
	}
	for _, name := range []string{"c", "b", "b2", "a", "never-there"} {
		if err := tryDelete(e, name); err != nil {
			t.Fatalf("delete %s: %v", name, err)
		}
	}
}

// Two changes that together make a circle, or that delete an item while
// another comes to require it: one of them is refused.
func TestConcurrentRequires(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	in := func(requires ...string) software.Input {
		return software.Input{Requires: requires, Script: "x", Verify: "true"}
	}
	for i := range 10 {
		put(t, e, "a", in())
		put(t, e, "b", in())
		race := []func() error{
			func() error { return tryPut(e, "a", in("b")) },
			func() error { return tryPut(e, "b", in("a")) },
		}
		if i%2 == 1 {
			race[1] = func() error { return tryDelete(e, "b") }
		}
		errc := make(chan error, 2)
		for _, f := range race {
			go func() { errc <- f() }()
		}
		refused := 0
		for range race {
			if err := <-errc; err != nil {
				if _, ok := resources.AsError(err); !ok {
					t.Fatal(err)
				}
				refused++
			}
		}
		if refused != 1 {
			t.Fatalf("round %d: %d refused", i, refused)
		}
		put(t, e, "a", in())
	}
}
