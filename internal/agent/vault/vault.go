// Package vault encrypts the agent's local secrets with the host data key
// (/etc/claudam-agent/data.key, 01 §7.7, 05 §3.4–3.5).
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// KeySize is the data key length.
const KeySize = 32

// Vault holds the data key.
type Vault struct {
	aead  cipher.AEAD
	keyID string
}

// ErrKeyMismatch means a ciphertext was produced under another data key.
var ErrKeyMismatch = errors.New("secret was encrypted with a different data key")

// New builds a vault from raw key bytes.
func New(key []byte) (*Vault, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("data key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead, keyID: KeyID(key)}, nil
}

// Load reads the data key file.
func Load(path string) (*Vault, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return New(b)
}

// Generate writes a new random data key file (mode 0400) if it does not exist.
func Generate(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	return os.WriteFile(path, key, 0o400)
}

// KeyID is the first 8 hex digits of the key's SHA-256 (05 §3.1).
func KeyID(key []byte) string {
	s := sha256.Sum256(key)
	return hex.EncodeToString(s[:])[:8]
}

// KeyID returns the id of the loaded key.
func (v *Vault) KeyID() string { return v.keyID }

func aad(name string, version int64) []byte {
	return []byte(name + "/" + strconv.FormatInt(version, 10))
}

// Seal encrypts plaintext for secret (name, version); each call uses a fresh
// random nonce.
func (v *Vault) Seal(name string, version int64, plaintext []byte) (ciphertext, nonce []byte, keyID string, err error) {
	nonce = make([]byte, v.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, nil, "", err
	}
	return v.aead.Seal(nil, nonce, plaintext, aad(name, version)), nonce, v.keyID, nil
}

// Open decrypts a secret.
func (v *Vault) Open(name string, version int64, ciphertext, nonce []byte, keyID string) ([]byte, error) {
	if keyID != v.keyID {
		return nil, ErrKeyMismatch
	}
	pt, err := v.aead.Open(nil, nonce, ciphertext, aad(name, version))
	if err != nil {
		return nil, errors.New("secret ciphertext failed authentication")
	}
	return pt, nil
}
