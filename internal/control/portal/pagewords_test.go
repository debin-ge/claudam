package portal

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The portal's pages show their own words for a refusal, never the English
// message of the API (12 §8.3): every reason, field and code these sources
// can answer has a line in web/tenant/src/lib/errors.ts.
func TestPagesHaveWordsForRefusals(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f) //nolint:gosec // this package's sources
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	page, err := os.ReadFile("../../../web/tenant/src/lib/errors.ts")
	if err != nil {
		t.Fatal(err)
	}
	table := func(name string) map[string]bool {
		_, rest, ok := strings.Cut(string(page), "const "+name+": Record<string, string> = {\n")
		body, _, end := strings.Cut(rest, "\n};\n")
		if !ok || !end {
			t.Fatalf("no table %s in errors.ts", name)
		}
		lines := map[string]bool{}
		for _, m := range regexp.MustCompile(`(?m)^  (\w+): "`).FindAllStringSubmatch(body, -1) {
			lines[m[1]] = true
		}
		return lines
	}
	find := func(pattern string) map[string]bool {
		found := map[string]bool{}
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(src.String(), -1) {
			found[m[1]] = true
		}
		return found
	}

	reasons := find(`(?:conflict\(|refuse\([\w.]+, resources\.\w+, )"(\w+)"`)
	fields := find(`invalid\("([\w-]+)"`)
	codes := find(`refuse\([\w.]+, resources\.Code(\w+), ""`)
	if len(reasons) < 10 || len(fields) < 8 || len(codes) < 6 {
		t.Fatalf("found too little: %v %v %v", reasons, fields, codes)
	}
	// Comes from the shared check of a key (tenants.ParseLoginKey), through app.
	fields["publicKey"] = true
	// So does the name of an API key.
	fields["name"] = true
	// Only a page with a fault of its own, or no page at all, gets these.
	delete(fields, "Content-Type")
	delete(fields, "signature")       // authenticated provider only
	delete(fields, "Idempotency-Key") // always provided by the client
	for _, name := range []string{"SoldOut", "ProductChanged", "KeyReused", "CannotRenew", "CheckoutClosed"} {
		reasons[name] = true
	}
	delete(codes, "Forbidden")
	delete(codes, "SchemaInvalidValue")
	// The pages go by the status, 500.
	delete(codes, "Internal")

	for _, c := range []struct {
		table  string
		wanted map[string]bool
	}{{"reasons", reasons}, {"fields", fields}, {"codes", codes}} {
		have := table(c.table)
		for name := range c.wanted {
			if !have[name] {
				t.Errorf("errors.ts, %s: no words for %s", c.table, name)
			}
		}
		for name := range have {
			if !c.wanted[name] && name != "Network" {
				t.Errorf("errors.ts, %s: %s is never answered", c.table, name)
			}
		}
	}
}
