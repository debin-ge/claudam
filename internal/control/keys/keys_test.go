package keys

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"filippo.io/age"

	"claudam/internal/pki"
)

func TestGenerateLoadAndRefuseIncomplete(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	d, gen, err := Ensure(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if gen == nil || gen.Recovery == "" {
		t.Fatal("first start must return the recovery identity")
	}
	// The recovery identity is not written anywhere in the directory.
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(b, []byte(gen.Recovery)) {
				t.Errorf("recovery identity stored in %s", p)
			}
		}
		return nil
	})
	// Backups encrypted to backup.pub open with the recovery identity.
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, d.Backup)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("hello"))
	_ = w.Close()
	id, err := age.ParseX25519Identity(gen.Recovery)
	if err != nil {
		t.Fatal(err)
	}
	r, err := age.Decrypt(&buf, id)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "hello" {
		t.Fatal("backup roundtrip")
	}
	// Release signatures verify with the published key.
	sig, _ := base64.StdEncoding.DecodeString(d.SignRelease("abc"))
	if !ed25519.Verify(d.ReleaseKey.Public().(ed25519.PublicKey), []byte("abc"), sig) {
		t.Fatal("release signature")
	}
	if err := pki.SignedBy(d.Client.CertPEM, d.ControlCA.CertPEM, pki.ClientAuth, now); err != nil {
		t.Fatal(err)
	}
	if d.Instance.Epoch != 1 || d.Instance.ControllerID == "" {
		t.Fatalf("instance: %+v", d.Instance)
	}

	// Second start loads without generating.
	d2, gen2, err := Ensure(dir, now)
	if err != nil || gen2 != nil {
		t.Fatalf("second start: %v %v", gen2, err)
	}
	if d2.Token != d.Token || d2.ClientPin() != d.ClientPin() {
		t.Fatal("reloaded keys differ")
	}
	if err := d2.SetEpoch(3); err != nil {
		t.Fatal(err)
	}
	if d3, _ := Load(dir); d3.Instance.Epoch != 3 {
		t.Fatal("epoch not persisted")
	}

	// Missing a file: refuse, do not regenerate.
	if err := os.Chmod(filepath.Join(dir, MasterKey), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, MasterKey)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Ensure(dir, now); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("incomplete directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, MasterKey)); err == nil {
		t.Fatal("missing key regenerated")
	}
}

func TestStrayFileIsNotEmpty(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600)
	if _, _, err := Ensure(dir, time.Now()); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("non-empty directory without keys: %v", err)
	}
}

// 03 §3.6: RotateClient keeps the old pair as client-prev.* until
// DropPrevClient; Load brings an unfinished rotation back.
func TestRotateClient(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	d, _, err := Ensure(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	oldPin := d.ClientPin()
	next, err := d.IssueClient(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RotateClient(next); err != nil {
		t.Fatal(err)
	}
	if d.ClientPin() == oldPin || d.PrevClientPin() != oldPin {
		t.Fatal("rotation did not swap the pairs")
	}
	l, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l.ClientPin() != d.ClientPin() || l.PrevClientPin() != oldPin {
		t.Fatal("unfinished rotation not reloaded")
	}
	if err := l.DropPrevClient(); err != nil {
		t.Fatal(err)
	}
	if l.PrevClientPair() != nil {
		t.Fatal("prev kept")
	}
	for _, f := range []string{PrevClientCert, PrevClientKey} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if l, err = Load(dir); err != nil || l.PrevClientPair() != nil {
		t.Fatalf("after drop: %v", err)
	}
}

// A rotation that stopped after each of its file writes loads as a usable
// directory: before client.crt was replaced the old pair is put back.
func TestRotateClientCrash(t *testing.T) {
	for stop := 1; stop <= 3; stop++ {
		dir := filepath.Join(t.TempDir(), "keys")
		d, _, err := Ensure(dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		old := d.ClientPair()
		next, err := d.IssueClient(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		// The files RotateClient writes, in its order; stop after `stop`.
		writes := []struct {
			name string
			data []byte
		}{{PrevClientKey, old.KeyPEM}, {PrevClientCert, old.CertPEM}, {ClientKey, next.KeyPEM}}
		for _, w := range writes[:stop] {
			p := filepath.Join(dir, w.name)
			_ = os.Chmod(p, 0o600)
			if err := os.WriteFile(p, w.data, 0o400); err != nil {
				t.Fatal(err)
			}
		}
		l, err := Load(dir)
		if err != nil {
			t.Fatalf("stop %d: %v", stop, err)
		}
		if !bytes.Equal(l.ClientPair().CertPEM, old.CertPEM) || l.PrevClientPair() != nil {
			t.Fatalf("stop %d: not back to the old pair", stop)
		}
		for _, f := range []string{PrevClientCert, PrevClientKey} {
			if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
				t.Fatalf("stop %d: %s left: %v", stop, f, err)
			}
		}
	}
}
