package vault

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func TestSealOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.key")
	if err := Generate(path); err != nil {
		t.Fatal(err)
	}
	v, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ct, n, kid, err := v.Seal("proxy-aB3xQ9", 2, []byte("pw"))
	if err != nil || kid != v.KeyID() || len(kid) != 8 {
		t.Fatal(err, kid)
	}
	ct2, n2, _, _ := v.Seal("proxy-aB3xQ9", 2, []byte("pw"))
	if bytes.Equal(n, n2) || bytes.Equal(ct, ct2) {
		t.Fatal("nonce reused")
	}
	pt, err := v.Open("proxy-aB3xQ9", 2, ct, n, kid)
	if err != nil || string(pt) != "pw" {
		t.Fatal(err)
	}
	if _, err := v.Open("proxy-aB3xQ9", 3, ct, n, kid); err == nil {
		t.Fatal("ciphertext bound to wrong version accepted")
	}
	other, _ := New(bytes.Repeat([]byte{1}, KeySize))
	if _, err := other.Open("proxy-aB3xQ9", 2, ct, n, kid); !errors.Is(err, ErrKeyMismatch) {
		t.Fatal("key mismatch not detected", err)
	}
}
