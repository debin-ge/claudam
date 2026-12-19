package resources

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
)

// SSH key formats on the access point (02 §6.1, §10.1). The checks are
// structural and need no SSH library; error messages never quote the key.

// SSH public key types.
const (
	KeyTypeEd25519   = "ssh-ed25519"
	KeyTypeECDSA256  = "ecdsa-sha2-nistp256"
	KeyTypeECDSA384  = "ecdsa-sha2-nistp384"
	KeyTypeECDSA521  = "ecdsa-sha2-nistp521"
	KeyTypeSKEd25519 = "sk-ssh-ed25519@openssh.com"
	KeyTypeSKECDSA   = "sk-ecdsa-sha2-nistp256@openssh.com"
)

// AuthorizedKeyTypes are the types a tenant may register (02 §10.1): no
// RSA, so that 240 accounts fit in one declaration.
var AuthorizedKeyTypes = []string{
	KeyTypeEd25519, KeyTypeECDSA256, KeyTypeECDSA384, KeyTypeECDSA521, KeyTypeSKEd25519, KeyTypeSKECDSA,
}

// MaxPublicKeyLine bounds one public key line (02 §10.1). The longest key
// of an allowed type is about 250 bytes; the rest is room for the
// application string of a security-key key.
const MaxPublicKeyLine = 512

var (
	errKeyLine = errors.New("must be one OpenSSH public key line: type and base64 data, no options, no comment")
	errKeyType = errors.New("key type not allowed")
	errKeyBlob = errors.New("key data does not match its type")
)

// CheckPublicKeyLine checks that line is exactly "<type> <base64>" with a
// type from types and a key blob that matches the type.
func CheckPublicKeyLine(line string, types []string) error {
	if len(line) == 0 || len(line) > MaxPublicKeyLine {
		return errKeyLine
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x21 && line[i] != ' ' || line[i] > 0x7e {
			return errKeyLine
		}
	}
	typ, b64, ok := strings.Cut(line, " ")
	if !ok || typ == "" || b64 == "" || strings.Contains(b64, " ") {
		return errKeyLine
	}
	if !slices.Contains(types, typ) {
		return errKeyType
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil {
		return errKeyLine
	}
	if !publicBlobOK(typ, blob) {
		return errKeyBlob
	}
	return nil
}

// sshReader reads the SSH wire format (RFC 4251 §5).
type sshReader struct {
	b   []byte
	bad bool
}

func (r *sshReader) uint32() uint32 {
	if r.bad || len(r.b) < 4 {
		r.bad = true
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *sshReader) string() []byte {
	n := r.uint32()
	if r.bad || uint64(n) > uint64(len(r.b)) {
		r.bad = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

// done reports whether everything was read without error and nothing
// is left over.
func (r *sshReader) done() bool { return !r.bad && len(r.b) == 0 }

func ecdhCurve(name string) (ecdh.Curve, string) {
	switch name {
	case KeyTypeECDSA256, KeyTypeSKECDSA:
		return ecdh.P256(), "nistp256"
	case KeyTypeECDSA384:
		return ecdh.P384(), "nistp384"
	case KeyTypeECDSA521:
		return ecdh.P521(), "nistp521"
	}
	return nil, ""
}

// readPublicKey reads one public key of type typ from r, after its type
// string.
func readPublicKey(r *sshReader, typ string) bool {
	switch typ {
	case KeyTypeEd25519, KeyTypeSKEd25519:
		if len(r.string()) != 32 {
			return false
		}
	case KeyTypeECDSA256, KeyTypeECDSA384, KeyTypeECDSA521, KeyTypeSKECDSA:
		curve, name := ecdhCurve(typ)
		if string(r.string()) != name {
			return false
		}
		// NewPublicKey accepts only an uncompressed point on the curve.
		if _, err := curve.NewPublicKey(r.string()); err != nil {
			return false
		}
	default:
		return false
	}
	if strings.HasPrefix(typ, "sk-") {
		app := r.string()
		if len(app) == 0 || len(app) > 256 {
			return false
		}
		for _, c := range app {
			if c < 0x20 || c > 0x7e {
				return false
			}
		}
	}
	return !r.bad
}

func publicBlobOK(typ string, blob []byte) bool {
	r := &sshReader{b: blob}
	if string(r.string()) != typ {
		return false
	}
	return readPublicKey(r, typ) && r.done()
}

// ---------- SSHPrivateKey secrets (02 §6.1) ----------

const (
	opensshBegin = "-----BEGIN OPENSSH PRIVATE KEY-----"
	opensshEnd   = "-----END OPENSSH PRIVATE KEY-----"
	opensshMagic = "openssh-key-v1\x00"
)

var errPrivateKey = errors.New("must be an unencrypted OpenSSH ed25519 private key")

// CheckSSHPrivateKey checks an SSHPrivateKey secret's privateKey: OpenSSH
// format, no passphrase, exactly one ed25519 key, ASCII only. The error
// never says more than that, so nothing about the key leaks into logs.
func CheckSSHPrivateKey(pem string) error {
	if len(pem) == 0 || len(pem) > SecretMaxBytes {
		return errPrivateKey
	}
	for i := 0; i < len(pem); i++ {
		if c := pem[i]; c > 0x7e || c < 0x20 && c != '\n' {
			return errPrivateKey
		}
	}
	lines := strings.Split(strings.TrimSuffix(pem, "\n"), "\n")
	if len(lines) < 3 || lines[0] != opensshBegin || lines[len(lines)-1] != opensshEnd {
		return errPrivateKey
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.Join(lines[1:len(lines)-1], ""))
	if err != nil || !bytes.HasPrefix(raw, []byte(opensshMagic)) {
		return errPrivateKey
	}
	r := &sshReader{b: raw[len(opensshMagic):]}
	cipher, kdf, kdfOpts, nkeys := r.string(), r.string(), r.string(), r.uint32()
	if string(cipher) != "none" || string(kdf) != "none" || len(kdfOpts) != 0 || nkeys != 1 {
		return errPrivateKey // encrypted, or not exactly one key
	}
	if !publicBlobOK(KeyTypeEd25519, r.string()) {
		return errPrivateKey
	}
	sec := r.string()
	if !r.done() || len(sec)%8 != 0 {
		return errPrivateKey
	}
	s := &sshReader{b: sec}
	check1, check2 := s.uint32(), s.uint32() // equal when not encrypted
	typ, pub, priv := s.string(), s.string(), s.string()
	if check1 != check2 || string(typ) != KeyTypeEd25519 || len(pub) != 32 || len(priv) != 64 {
		return errPrivateKey
	}
	s.string() // comment
	// Padding is 1, 2, 3, … up to the block size.
	for i, c := range s.b {
		if int(c) != i+1 {
			return errPrivateKey
		}
	}
	if s.bad {
		return errPrivateKey
	}
	return nil
}
