// Package core holds the rules both claudam-control and claudam-agent must compute
// identically: tenant ids, slots, VMIDs, addresses, names, ownership markers
// and capacity admission (docs/07-facts-and-environment.md §3).
package core

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
)

// IDAlphabet is letters and digits minus the six confusable characters
// 0 O o 1 l I (56 characters).
const IDAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz"

// IDLength is fixed: the VNet name tn<id> must fit in 8 characters.
const IDLength = 6

// NewTenantID returns a cryptographically random tenant id.
func NewTenantID() (string, error) {
	return randomString(IDAlphabet, IDLength)
}

func randomString(alphabet string, n int) (string, error) {
	max := big.NewInt(int64(len(alphabet)))
	var b strings.Builder
	for i := 0; i < n; i++ {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String(), nil
}

// ValidTenantID reports whether s is a well-formed tenant id.
func ValidTenantID(s string) bool {
	if len(s) != IDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(IDAlphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}

// IDKey is the case-insensitive key used for duplicate checks: two ids that
// differ only by case are never both issued.
func IDKey(id string) string { return strings.ToLower(id) }

// NewIDUnique draws ids until exists reports the case-folded key unused.
func NewIDUnique(exists func(key string) (bool, error)) (string, error) {
	for i := 0; i < 64; i++ {
		id, err := NewTenantID()
		if err != nil {
			return "", err
		}
		taken, err := exists(IDKey(id))
		if err != nil {
			return "", err
		}
		if !taken {
			return id, nil
		}
	}
	return "", fmt.Errorf("could not find an unused tenant id after 64 attempts")
}

// PasswordAlphabet is the character set for generated work-VM root
// passwords: the same as tenant ids (01 §8.2).
const PasswordAlphabet = IDAlphabet

// PasswordLength is the generated root password length (suggested value).
const PasswordLength = 20

// NewPassword returns a random password. Callers must never log it.
func NewPassword() (string, error) { return randomString(PasswordAlphabet, PasswordLength) }
