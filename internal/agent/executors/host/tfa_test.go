package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSecret stands in for every secret in these fixtures; no error may
// quote it.
const fakeSecret = "otpauth://totp/test?secret=NOTAREALSECRET"

// RootSecondFactor against the shapes in 07 §2.18. The first case is the
// structure the owner read back on pve01 (2026-12-14), secrets
// replaced.
func TestRootSecondFactor(t *testing.T) {
	cases := []struct {
		name, cfg string
		want      bool
		wantErr   bool
	}{
		{"readback: one totp, enable left out", `{"users":{"root@pam":{"totp":[{"created":1797227321,"description":"x","entry":"` + fakeSecret + `","id":"97c88a8f-ae32-4b98-8697-57ceb1f79993"}]}}}`, true, false},
		{"totp used once: entry is an object", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"entry":{"totp":"` + fakeSecret + `","last-count":5}}]}}}`, true, false},
		{"totp explicitly enabled", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"enable":true,"entry":"` + fakeSecret + `"}]}}}`, true, false},
		{"only entry disabled", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"enable":false,"entry":"` + fakeSecret + `"}]}}}`, false, false},
		{"one disabled, one enabled", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"enable":false,"entry":"x"},{"id":"b","created":2,"entry":"x"}]}}}`, true, false},
		{"webauthn", `{"users":{"root@pam":{"webauthn":[{"id":"a","created":1,"entry":{"cred":"` + fakeSecret + `"}}]}},"webauthn":{"rp":"x"}}`, true, false},
		{"u2f", `{"users":{"root@pam":{"u2f":[{"id":"a","created":1,"entry":{}}]}}}`, true, false},
		{"yubico", `{"users":{"root@pam":{"yubico":[{"id":"a","created":1,"entry":"ccccccabcdef"}]}}}`, true, false},
		{"recovery keys only", `{"users":{"root@pam":{"recovery":{"secret":"` + fakeSecret + `","entries":["h1",null],"created":1}}}}`, true, false},
		{"disabled totp plus recovery keys", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"enable":false,"entry":"x"}],"recovery":{"secret":"s","entries":[],"created":1}}}}`, true, false},
		{"locked out still has a factor", `{"users":{"root@pam":{"totp":[{"id":"a","created":1,"entry":"x"}],"totp-locked":true,"tfa-locked-until":4102444800}}}`, true, false},
		{"another user only", `{"users":{"xroot@pam":{"totp":[{"id":"a","created":1,"entry":"x"}]},"root@pve":{"totp":[{"id":"b","created":1,"entry":"x"}]}}}`, false, false},
		{"root with no entries", `{"users":{"root@pam":{}}}`, false, false},
		{"recovery null", `{"users":{"root@pam":{"recovery":null}}}`, false, false},
		{"no users", `{}`, false, false},
		{"webauthn config only", `{"webauthn":{"rp":"x","origin":"https://x:8006"}}`, false, false},
		{"empty file", ``, false, true},
		{"old line format", "user:root@pam:" + fakeSecret + "\n", false, true},
		{"truncated", `{"users":{"root@pam":{"totp":[{"entry":"` + fakeSecret, false, true},
		{"users not an object", `{"users":["` + fakeSecret + `"]}`, false, true},
		{"enable not a bool", `{"users":{"root@pam":{"totp":[{"enable":"` + fakeSecret + `"}]}}}`, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := RootSecondFactor([]byte(c.cfg))
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
			if got != c.want {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			if err != nil && (strings.Contains(err.Error(), "NOTAREALSECRET") || strings.Contains(err.Error(), "otpauth")) {
				t.Fatalf("error quotes the file: %v", err)
			}
		})
	}
}

func TestReadRootSecondFactor(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "tfa.cfg")
	if got, err := ReadRootSecondFactor(missing); got || err != nil {
		t.Fatalf("missing file: %v, %v", got, err)
	}
	if err := os.WriteFile(missing, []byte(`{"users":{"root@pam":{"totp":[{"id":"a","created":1,"entry":"x"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRootSecondFactor(missing); !got || err != nil {
		t.Fatalf("configured: %v, %v", got, err)
	}
	if _, err := ReadRootSecondFactor(dir); err == nil {
		t.Fatal("reading a directory should fail")
	}
}
