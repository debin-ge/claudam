package server

import (
	"crypto/sha256"
	"encoding/hex"
)

func pinOf(spki []byte) string {
	s := sha256.Sum256(spki)
	return "sha256:" + hex.EncodeToString(s[:])
}
