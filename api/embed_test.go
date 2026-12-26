package api

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDocumentsParse(t *testing.T) {
	for name, b := range map[string][]byte{"public": Public, "agent": Agent, "user": User} {
		var doc struct {
			OpenAPI string         `yaml:"openapi"`
			Paths   map[string]any `yaml:"paths"`
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if doc.OpenAPI == "" || len(doc.Paths) == 0 {
			t.Fatalf("%s: no paths", name)
		}
	}
	var pub struct {
		Paths map[string]any `yaml:"paths"`
	}
	_ = yaml.Unmarshal(Public, &pub)
	for _, p := range []string{"/api/v1/tenants", "/api/v1/tenants/{id}", "/api/v1/tenants/{id}/credentials",
		"/api/v1/tenants/{id}/actions/{action}", "/api/v1/proxies", "/api/v1/proxies/import", "/api/v1/proxies/{id}"} {
		if pub.Paths[p] == nil {
			t.Errorf("public API lacks %s", p)
		}
	}
}
