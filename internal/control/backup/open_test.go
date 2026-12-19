package backup_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
)

// TestOpen reads a real backup back the way claudam-deploy restore does
// (09 §13.6): the dump with its read-only mark, every key file with its
// mode, and nothing else.
func TestOpen(t *testing.T) {
	e := newEnv(t)
	res, err := e.b.Once(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	o, err := backup.Open(f, e.recovery)
	if err != nil {
		t.Fatal(err)
	}
	if o.Manifest.ControllerID != e.keys.Inst().ControllerID || o.Manifest.Epoch != e.keys.Inst().Epoch {
		t.Fatalf("manifest %+v", o.Manifest)
	}
	if !bytes.Contains(o.DB, []byte(backup.RestoredReason)) {
		t.Fatal("db.sql lacks the read-only mark")
	}
	got := map[string]backup.KeyFile{}
	for _, k := range o.Keys {
		got[k.Name] = k
	}
	for _, name := range keys.All {
		want, err := os.ReadFile(filepath.Join(e.keys.Path, name))
		if err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(filepath.Join(e.keys.Path, name))
		if k, ok := got[name]; !ok || !bytes.Equal(k.Data, want) || k.Mode != st.Mode().Perm() {
			t.Errorf("%s: present=%v mode %v want %v", name, ok, k.Mode, st.Mode().Perm())
		}
	}

	// Another key does not open it, and says so without quoting anything.
	//lint:ignore SA1019 X25519 is the backups' decided format (08 §2.12).
	other, _ := age.GenerateX25519Identity()
	f2, _ := os.Open(res.Path)
	defer f2.Close()
	if _, err := backup.Open(f2, other); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("other key: %v", err)
	}
}

// TestOpenRefuses covers backups that must not be restored: a dump that
// does not match the manifest, an incomplete key directory, and entries
// that would land outside keys/.
func TestOpenRefuses(t *testing.T) {
	//lint:ignore SA1019 X25519 is the backups' decided format (08 §2.12).
	id, _ := age.GenerateX25519Identity()
	db := []byte("SELECT 1;\n")
	sum := sha256.Sum256(db)
	man, _ := json.Marshal(backup.Manifest{Version: "v", ControllerID: "c", Epoch: 1, DBSHA256: hex.EncodeToString(sum[:])})
	allKeys := func() map[string]string {
		m := map[string]string{}
		for _, k := range keys.All {
			m["keys/"+k] = "x"
		}
		return m
	}
	build := func(entries map[string]string, dbData []byte) []byte {
		var buf bytes.Buffer
		w, err := age.Encrypt(&buf, id.Recipient())
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(w)
		add := func(name string, data []byte) {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			_, _ = tw.Write(data)
		}
		add("manifest.json", man)
		add("db.sql", dbData)
		for n, d := range entries {
			add(n, []byte(d))
		}
		_ = tw.Close()
		_ = w.Close()
		return buf.Bytes()
	}
	if _, err := backup.Open(bytes.NewReader(build(allKeys(), db)), id); err != nil {
		t.Fatalf("a good one: %v", err)
	}
	if _, err := backup.Open(bytes.NewReader(build(allKeys(), []byte("DROP TABLE x;\n"))), id); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("tampered dump: %v", err)
	}
	m := allKeys()
	delete(m, "keys/"+keys.MasterKey)
	if _, err := backup.Open(bytes.NewReader(build(m, db)), id); err == nil || !strings.Contains(err.Error(), keys.MasterKey) {
		t.Errorf("incomplete keys: %v", err)
	}
	for _, bad := range []string{"keys/../etc/passwd", "keys//x", "other.txt", "keys/./x"} {
		m := allKeys()
		m[bad] = "x"
		if _, err := backup.Open(bytes.NewReader(build(m, db)), id); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := backup.ParseRecoveryKey(strings.NewReader("not a key\n")); err == nil || strings.Contains(err.Error(), "not a key") {
		t.Errorf("bad recovery key: %v", err)
	}
}
