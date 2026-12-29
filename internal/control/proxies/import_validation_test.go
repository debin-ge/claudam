package proxies_test

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"claudam/internal/control/proxies"
)

func TestProxyImportValidation(t *testing.T) {
	pw := rand.Text()
	row := func(user, password string) string {
		return fmt.Sprintf(`{"address":"1.2.3.10","port":1080,"username":"%s","password":"%s"}`, user, password)
	}
	valid := row("user", pw)
	for name, body := range map[string]string{
		"null":             "null",
		"trailing":         "[" + valid + "] []",
		"trailing garbage": "[" + valid + "] invalid",
		"unknown field":    `[{"` + pw + `":1}]`,
	} {
		out, _, err := proxies.Parse(t.Context(), []byte(body), "application/json", resolver)
		if err == nil || len(out) != 0 || strings.Contains(err.Error(), pw) {
			t.Errorf("%s: expected rejection without echoing input", name)
		}
	}
	for name, invalid := range map[string]string{
		"invalid UTF-8": row("user", pw+"\xff"),
		"NUL username":  row(`user\u0000`, pw),
	} {
		out, skipped, err := proxies.Parse(t.Context(), []byte("["+invalid+","+valid+"]"), "application/json", resolver)
		if err != nil || len(out) != 1 || out[0].Line != 2 || out[0].Password != pw || len(skipped) != 1 || skipped[0].Line != 1 {
			t.Errorf("%s: only the malformed row should be skipped", name)
		}
	}
}
