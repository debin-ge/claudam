package agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/resources"
)

// sshKeySecret builds a PUT /v1/secrets body around a key generated at test
// time; no private key is ever committed.
func sshKeySecret(t *testing.T, typ, passphrase string) ([]byte, string) {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var b *pem.Block
	if passphrase == "" {
		b, err = ssh.MarshalPrivateKey(k, "")
	} else {
		b, err = ssh.MarshalPrivateKeyWithPassphrase(k, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(b))
	body, _ := json.Marshal(map[string]any{"type": typ, "data": map[string]string{"privateKey": key}})
	return body, key
}

// 02 §6.1: platkey-<id> and aphost-<id> are SSHPrivateKey secrets.
func TestSSHPrivateKeySecrets(t *testing.T) {
	for _, name := range []string{"platkey-aB3xQ9", "aphost-aB3xQ9"} {
		body, _ := sshKeySecret(t, resources.SecretSSHPrivateKey, "")
		typ, _, err := secretPlain(name, body)
		if err != nil || typ != resources.SecretSSHPrivateKey {
			t.Fatalf("%s: %s %v", name, typ, err)
		}
		// Wrong type for the name.
		body, _ = sshKeySecret(t, resources.SecretPasswordHash, "")
		if _, _, err := secretPlain(name, body); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
			t.Fatalf("%s as PasswordHash: %v", name, err)
		}
		// Encrypted: refused, and the error says nothing about the key.
		body, key := sshKeySecret(t, resources.SecretSSHPrivateKey, "not-a-real-passphrase")
		_, _, err = secretPlain(name, body)
		if resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
			t.Fatalf("%s encrypted: %v", name, err)
		}
		lines := strings.Split(key, "\n")
		for _, l := range lines[1 : len(lines)-2] {
			if strings.Contains(err.Error(), l) {
				t.Fatalf("error quotes the key")
			}
		}
	}
	// A key under a proxy- name is not a proxy credential.
	body, _ := sshKeySecret(t, resources.SecretSSHPrivateKey, "")
	if _, _, err := secretPlain("proxy-aB3xQ9", body); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("key as proxy credentials: %v", err)
	}
	if _, _, err := secretPlain("apkey-aB3xQ9", body); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("unknown prefix: %v", err)
	}
}
