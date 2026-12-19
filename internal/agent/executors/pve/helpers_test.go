package pve_test

import (
	"crypto/sha256"
	"fmt"

	"claudam/internal/agent/executors/pve"
)

func fpOf(der []byte) string {
	s := sha256.Sum256(der)
	return pve.NormalizeFingerprint(fmt.Sprintf("%x", s[:]))
}
