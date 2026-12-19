//go:build weblab

package weblab

import (
	"encoding/base32"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/credential"
)

// operator is you at the web admin (03 §4.9): the admin token, and the
// password and authenticator set through it. The password and the
// authenticator secret exist only in this test's memory.
type operator struct {
	admin    string
	password string
	secret   []byte
	last     int64 // the last time step a code was used for
}

// setCredential sets the password and the authenticator through the local
// name with the admin token, and confirms them with a code (03 §4.9).
func (o *operator) setCredential(t *testing.T) {
	t.Helper()
	o.password = randomHex(16)
	a := fetch(t, "PUT", apiAddr, apiAddr, "/api/v1/system/admin-credential", o.admin, map[string]string{"password": o.password})
	var put struct {
		OtpauthURI string `json:"otpauthUri"`
	}
	if a.code != 200 || json.Unmarshal(a.body, &put) != nil {
		t.Fatalf("PUT admin-credential: %d", a.code)
	}
	u, err := url.Parse(put.OtpauthURI)
	if err != nil || u.Scheme != "otpauth" || u.Host != "totp" {
		t.Fatal("PUT admin-credential: not an otpauth://totp/ URI")
	}
	q := u.Query()
	if q.Get("algorithm") != "SHA1" || q.Get("digits") != "6" || q.Get("period") != "30" || q.Get("issuer") != "claudam" {
		t.Fatalf("otpauth parameters: algorithm=%s digits=%s period=%s issuer=%s",
			q.Get("algorithm"), q.Get("digits"), q.Get("period"), q.Get("issuer"))
	}
	o.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(q.Get("secret")))
	if err != nil || len(o.secret) != 20 {
		t.Fatal("otpauth secret is not 20 bytes of base32")
	}
	a = fetch(t, "POST", apiAddr, apiAddr, "/api/v1/system/admin-credential/confirm", o.admin, map[string]string{"code": o.code(t)})
	if a.code != 200 || !strings.Contains(string(a.body), `"set":true`) {
		t.Fatalf("confirm admin-credential: %d %s", a.code, a.body)
	}
}

// code is the authenticator's code for a time step not used before:
// claudam-control accepts one step either side of now and never the same
// step twice (03 §4.9), so a third code within one step waits.
func (o *operator) code(t *testing.T) string {
	t.Helper()
	for {
		now := credential.Step(time.Now())
		if step := max(now-1, o.last+1); step <= now+1 {
			o.last = step
			return credential.Code(o.secret, step)
		}
		time.Sleep(time.Second)
	}
}
