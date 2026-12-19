package api

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
)

// Every route the server registers is in api/public/openapi.yaml and every
// operation there is served: the file and the code must not drift apart
// (CLAUDE.md). A path parameter enum, like {action} with its list, stands
// for one route per value. DELETE /api/v1/hosts/{h} was in the file for a
// long time without any code behind it.
func TestRoutesMatchOpenAPI(t *testing.T) {
	s := New(&Server{})
	param := regexp.MustCompile(`\{[^}]+\}`)
	norm := func(method, path string) string { return method + " " + param.ReplaceAllString(path, "{}") }

	served := map[string]bool{}
	for _, p := range s.patterns {
		method, path, _ := strings.Cut(p, " ")
		served[norm(method, path)] = true
	}

	var doc struct {
		Components struct {
			Parameters map[string]yaml.Node `yaml:"parameters"`
		} `yaml:"components"`
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(apidoc.Public, &doc); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for path, ops := range doc.Paths {
		var shared []yaml.Node
		if n, ok := ops["parameters"]; ok {
			for _, c := range n.Content {
				shared = append(shared, *c)
			}
		}
		for method, op := range ops {
			if method == "parameters" {
				continue
			}
			m := strings.ToUpper(method)
			paths := []string{path}
			for name, values := range pathEnums(t, op, shared) {
				var next []string
				for _, p := range paths {
					for _, v := range values {
						next = append(next, strings.ReplaceAll(p, "{"+name+"}", v))
					}
				}
				paths = next
			}
			for _, p := range paths {
				documented[norm(m, p)] = true
			}
		}
	}

	var missingDoc, missingCode []string
	for r := range served {
		if !documented[r] {
			missingDoc = append(missingDoc, r)
		}
	}
	for r := range documented {
		if !served[r] {
			missingCode = append(missingCode, r)
		}
	}
	slices.Sort(missingDoc)
	slices.Sort(missingCode)
	if len(missingDoc) > 0 {
		t.Errorf("served but not in openapi.yaml:\n  %s", strings.Join(missingDoc, "\n  "))
	}
	if len(missingCode) > 0 {
		t.Errorf("in openapi.yaml but not served:\n  %s", strings.Join(missingCode, "\n  "))
	}
}

// pathEnums returns the path parameters of an operation that list their
// values (schema.enum), from the operation's own parameters and the path's.
// References to components are not followed: none of them carries an enum.
func pathEnums(t *testing.T, op yaml.Node, shared []yaml.Node) map[string][]string {
	t.Helper()
	var o struct {
		Parameters []yaml.Node `yaml:"parameters"`
	}
	if err := op.Decode(&o); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, n := range append(slices.Clone(shared), o.Parameters...) {
		var p struct {
			Name   string `yaml:"name"`
			In     string `yaml:"in"`
			Schema struct {
				Enum []string `yaml:"enum"`
			} `yaml:"schema"`
		}
		if err := n.Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.In == "path" && len(p.Schema.Enum) > 0 {
			out[p.Name] = p.Schema.Enum
		}
	}
	return out
}
