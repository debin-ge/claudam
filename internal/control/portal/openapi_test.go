package portal

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
)

// spec is api/user/openapi.yaml as far as these tests need it.
type spec struct {
	Components struct {
		Schemas   map[string]*schema  `yaml:"schemas"`
		Responses map[string]response `yaml:"responses"`
	} `yaml:"components"`
	Paths map[string]map[string]operation `yaml:"paths"`
}

type operation struct {
	Security   *[]any `yaml:"security"`
	Parameters []struct {
		Name   string `yaml:"name"`
		In     string `yaml:"in"`
		Schema schema `yaml:"schema"`
	} `yaml:"parameters"`
	Responses map[string]response `yaml:"responses"`
}

type response struct {
	Ref     string `yaml:"$ref"`
	Content map[string]struct {
		Schema *schema `yaml:"schema"`
	} `yaml:"content"`
}

type schema struct {
	Ref        string             `yaml:"$ref"`
	Type       any                `yaml:"type"`
	Properties map[string]*schema `yaml:"properties"`
	Required   []string           `yaml:"required"`
	Items      *schema            `yaml:"items"`
	Enum       []any              `yaml:"enum"`
	AnyOf      []*schema          `yaml:"anyOf"`
	Additional *bool              `yaml:"additionalProperties"`
}

var loadSpec = sync.OnceValue(func() *spec {
	var d spec
	if err := yaml.Unmarshal(apidoc.User, &d); err != nil {
		panic(err)
	}
	return &d
})

// specRoute is one operation with the values of its path enums filled in.
type specRoute struct {
	method, path string
	public       bool
	op           operation
}

func specRoutes() []specRoute {
	var out []specRoute
	for path, ops := range loadSpec().Paths {
		for method, op := range ops {
			paths := []string{path}
			for _, p := range op.Parameters {
				if p.In != "path" || len(p.Schema.Enum) == 0 {
					continue
				}
				var next []string
				for _, x := range paths {
					for _, v := range p.Schema.Enum {
						next = append(next, strings.ReplaceAll(x, "{"+p.Name+"}", fmt.Sprint(v)))
					}
				}
				paths = next
			}
			for _, p := range paths {
				out = append(out, specRoute{method: strings.ToUpper(method), path: Prefix + p, public: op.Security != nil, op: op})
			}
		}
	}
	slices.SortFunc(out, func(a, b specRoute) int { return strings.Compare(a.path+a.method, b.path+b.method) })
	return out
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// The routes served and the file are the same, and so is which of them
// need no login.
func TestRoutesMatchOpenAPI(t *testing.T) {
	x := newEnv(t)
	line := func(pattern string, public bool) string {
		return fmt.Sprintf("%s public=%v", pathParam.ReplaceAllString(pattern, "{}"), public)
	}
	var served, documented []string
	for _, rt := range x.s.routes {
		served = append(served, line(rt.pattern, rt.public))
	}
	for _, r := range specRoutes() {
		documented = append(documented, line(r.method+" "+r.path, r.public))
	}
	slices.Sort(served)
	slices.Sort(documented)
	if !slices.Equal(served, documented) {
		t.Fatalf("served:\n  %s\ndocumented:\n  %s", strings.Join(served, "\n  "), strings.Join(documented, "\n  "))
	}
}

// Every object the portal answers with lists its fields and allows no
// others, so the check of each answer in these tests means something.
func TestSchemasAreClosed(t *testing.T) {
	var walk func(where string, s *schema)
	walk = func(where string, s *schema) {
		if s == nil || s.Ref != "" {
			return
		}
		if s.Properties != nil && (s.Additional == nil || *s.Additional) && !strings.HasSuffix(where, ".details") {
			t.Errorf("%s lists properties and allows others", where)
		}
		for k, p := range s.Properties {
			walk(where+"."+k, p)
		}
		walk(where+"[]", s.Items)
		for _, a := range s.AnyOf {
			walk(where, a)
		}
	}
	for name, s := range loadSpec().Components.Schemas {
		walk(name, s)
	}
	for _, r := range specRoutes() {
		for status, resp := range r.op.Responses {
			for _, c := range resp.Content {
				walk(r.method+" "+r.path+" "+status, c.Schema)
			}
		}
	}
}

// checkAnswer compares an answer with what the file says about it: every
// field listed, none missing, of the right type.
func checkAnswer(t testing.TB, method, path string, status int, body []byte) {
	t.Helper()
	for _, r := range specRoutes() {
		re := "^" + regexp.MustCompile(`\\\{[^}]+\\\}`).ReplaceAllString(regexp.QuoteMeta(r.path), `[^/]+`) + "$"
		if r.method != method || !regexp.MustCompile(re).MatchString(path) {
			continue
		}
		resp, ok := r.op.Responses[fmt.Sprint(status)]
		if !ok {
			if status < 400 {
				t.Fatalf("%s %s answered %d, which the OpenAPI file does not list", method, path, status)
			}
			resp = r.op.Responses["default"]
		}
		if name, ok := strings.CutPrefix(resp.Ref, "#/components/responses/"); ok {
			resp = loadSpec().Components.Responses[name]
		}
		c, ok := resp.Content["application/json"]
		if !ok {
			if len(body) != 0 {
				t.Fatalf("%s %s: %d should have no body: %s", method, path, status, body)
			}
			return
		}
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatalf("%s %s: %d: not JSON: %s", method, path, status, body)
		}
		if err := c.Schema.check("$", v); err != nil {
			t.Fatalf("%s %s: %d does not match the OpenAPI file: %v\n%s", method, path, status, err, body)
		}
		return
	}
}

func (s *schema) check(where string, v any) error {
	if name, ok := strings.CutPrefix(s.Ref, "#/components/schemas/"); ok {
		x := loadSpec().Components.Schemas[name]
		if x == nil {
			return fmt.Errorf("%s: no schema %s", where, name)
		}
		return x.check(where, v)
	}
	if len(s.AnyOf) > 0 {
		var err error
		for _, a := range s.AnyOf {
			if err = a.check(where, v); err == nil {
				return nil
			}
		}
		return err
	}
	types, _ := s.Type.([]any)
	if one, ok := s.Type.(string); ok {
		types = []any{one}
	}
	got := "null"
	switch n := v.(type) {
	case map[string]any:
		got = "object"
	case []any:
		got = "array"
	case string:
		got = "string"
	case bool:
		got = "boolean"
	case float64:
		got = "number"
		if n == float64(int64(n)) && slices.Contains(types, any("integer")) {
			got = "integer"
		}
	}
	if !slices.Contains(types, any(got)) {
		return fmt.Errorf("%s is %s, want %v", where, got, types)
	}
	if len(s.Enum) > 0 && v != nil && !slices.Contains(s.Enum, v) {
		return fmt.Errorf("%s is %v, want one of %v", where, v, s.Enum)
	}
	switch n := v.(type) {
	case map[string]any:
		for _, k := range s.Required {
			if _, ok := n[k]; !ok {
				return fmt.Errorf("%s.%s is missing", where, k)
			}
		}
		for k, e := range n {
			p := s.Properties[k]
			if p == nil {
				if s.Additional != nil && !*s.Additional {
					return fmt.Errorf("%s.%s is not listed", where, k)
				}
				continue
			}
			if err := p.check(where+"."+k, e); err != nil {
				return err
			}
		}
	case []any:
		for i, e := range n {
			if err := s.Items.check(fmt.Sprintf("%s[%d]", where, i), e); err != nil {
				return err
			}
		}
	}
	return nil
}
