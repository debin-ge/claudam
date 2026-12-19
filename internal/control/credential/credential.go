// Package credential is the web admin's login secret (08 rule 8.11, 03
// §4.9): the password, stored as an argon2id hash in the PHC string format,
// and the authenticator's one-time codes after RFC 6238 (HMAC-SHA1, 6
// digits, 30 s steps, one step either way).
//
// Nothing here logs, and no error carries a password, a secret or a code.
package credential

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Params are the argon2id parameters of a hash.
type Params struct {
	// Memory in KiB, Time the passes, Threads the lanes.
	Memory  uint32
	Time    uint32
	Threads uint8
}

// Default is what new hashes use (03 §4.9): 64 MiB, 3 passes, 1 lane.
var Default = Params{Memory: 64 * 1024, Time: 3, Threads: 1}

const (
	saltLen = 16
	keyLen  = 32
)

// Password limits (03 §4.9): at least 12 characters, at most 1024 bytes.
const (
	MinPasswordChars = 12
	MaxPasswordBytes = 1024
)

// ErrPasswordShort and ErrPasswordLong are the two password rules.
var (
	ErrPasswordShort = errors.New("the password needs at least 12 characters")
	ErrPasswordLong  = errors.New("the password is longer than 1024 bytes")
)

// CheckPassword applies the length rules and nothing else (NIST: length
// over composition).
func CheckPassword(pw string) error {
	if len(pw) > MaxPasswordBytes {
		return ErrPasswordLong
	}
	if utf8.RuneCountInString(pw) < MinPasswordChars {
		return ErrPasswordShort
	}
	return nil
}

var b64 = base64.RawStdEncoding

// Hash returns the PHC string of pw with a new random salt:
// $argon2id$v=19$m=65536,t=3,p=1$<salt>$<hash>.
func Hash(pw string, p Params) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, p.Time, p.Memory, p.Threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.Memory, p.Time, p.Threads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// phc is a parsed PHC string.
type phc struct {
	p         Params
	salt, key []byte
}

var errPHC = errors.New("not an argon2id PHC string")

func parsePHC(s string) (phc, error) {
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return phc{}, errPHC
	}
	var out phc
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return phc{}, errPHC
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return phc{}, errPHC
		}
		switch k {
		case "m":
			out.p.Memory = uint32(n)
		case "t":
			out.p.Time = uint32(n)
		case "p":
			if n > 255 {
				return phc{}, errPHC
			}
			out.p.Threads = uint8(n)
		default:
			return phc{}, errPHC
		}
	}
	if out.p.Memory == 0 || out.p.Time == 0 || out.p.Threads == 0 {
		return phc{}, errPHC
	}
	var err error
	if out.salt, err = b64.DecodeString(parts[4]); err != nil || len(out.salt) == 0 {
		return phc{}, errPHC
	}
	if out.key, err = b64.DecodeString(parts[5]); err != nil || len(out.key) == 0 {
		return phc{}, errPHC
	}
	return out, nil
}

// ParamsOf returns the parameters a PHC string was made with.
func ParamsOf(hash string) (Params, error) {
	h, err := parsePHC(hash)
	return h.p, err
}

// Verify reports whether pw matches the PHC string, in constant time over
// the derived key.
func Verify(hash, pw string) (bool, error) {
	h, err := parsePHC(hash)
	if err != nil {
		return false, err
	}
	key := argon2.IDKey([]byte(pw), h.salt, h.p.Time, h.p.Memory, h.p.Threads, uint32(len(h.key)))
	return subtle.ConstantTimeCompare(key, h.key) == 1, nil
}

// Dummy returns a PHC string of a random password with p: a login while
// no password is set still pays for one hash (03 §4.9).
func Dummy(p Params) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return Hash(b64.EncodeToString(b), p)
}

// ---------- one-time codes ----------

// One-time code parameters (RFC 6238 as 03 §4.9 fixes them).
const (
	SecretLen = 20
	Digits    = 6
	Period    = 30
	// Skew is how many steps either way are accepted.
	Skew = 1
)

// NewSecret returns a new authenticator secret: 20 random bytes.
func NewSecret() ([]byte, error) {
	b := make([]byte, SecretLen)
	_, err := rand.Read(b)
	return b, err
}

// Step is the time step of t: Unix seconds divided by 30.
func Step(t time.Time) int64 { return t.Unix() / Period }

// Code is the 6-digit HOTP value (RFC 4226) of secret at counter step.
func Code(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

// Match checks code against the steps around now (one either way) that are
// later than lastStep, so a code that was used once is never taken again
// (03 §4.9). It returns the step that matched. Every candidate step is
// computed and compared, whatever the input, so the time taken does not
// depend on which one (if any) matched.
func Match(secret []byte, code string, now time.Time, lastStep int64) (int64, bool) {
	well := len(code) == Digits
	for _, c := range code {
		if c < '0' || c > '9' {
			well = false
		}
	}
	want := []byte(code)
	if !well {
		want = []byte("xxxxxx")
	}
	cur := Step(now)
	var got int64
	ok := 0
	for s := cur - Skew; s <= cur+Skew; s++ {
		eq := subtle.ConstantTimeCompare([]byte(Code(secret, s)), want)
		fresh := subtle.ConstantTimeLessOrEq(int(lastStep+1), int(s))
		hit := eq & fresh & (1 - ok)
		got = int64(subtle.ConstantTimeSelect(hit, int(s), int(got)))
		ok |= hit
	}
	if !well {
		return 0, false
	}
	return got, ok == 1
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// OTPAuthURI is the link an authenticator app imports (03 §4.9), word for
// word: otpauth://totp/claudam:admin?secret=<base32>&issuer=claudam&
// algorithm=SHA1&digits=6&period=30. It holds the secret.
func OTPAuthURI(secret []byte) string {
	return "otpauth://totp/claudam:admin?secret=" + b32.EncodeToString(secret) +
		"&issuer=claudam&algorithm=SHA1&digits=" + strconv.Itoa(Digits) + "&period=" + strconv.Itoa(Period)
}
