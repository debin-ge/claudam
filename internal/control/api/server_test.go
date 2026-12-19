package api

import (
	"strings"
	"testing"
)

func TestRedactedRemovesSecrets(t *testing.T) {
	body := []byte(`{"rootPassword":"hunter2","proxies":[{"address":"1.2.3.4","password":"p@ss"}],"nested":{"platformPrivateKey":"k","token":"t"},"note":"ok"}`)
	got := string(Redacted(body))
	for _, leak := range []string{"hunter2", "p@ss", `"k"`, `"t"`} {
		if strings.Contains(got, leak) {
			t.Fatalf("audit summary leaks %s: %s", leak, got)
		}
	}
	if !strings.Contains(got, `"note":"ok"`) || !strings.Contains(got, `"address":"1.2.3.4"`) {
		t.Fatalf("non-secret fields lost: %s", got)
	}
	if s := string(Redacted([]byte("1.2.3.4,80,user,secret\n"))); strings.Contains(s, "secret") {
		t.Fatalf("non-JSON body leaked: %s", s)
	}
	if Redacted(nil) != nil {
		t.Fatal("empty body")
	}
}
