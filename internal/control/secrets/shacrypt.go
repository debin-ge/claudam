package secrets

import (
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"strings"
)

// SHA-512 crypt ($6$, Ulrich Drepper's "Unix crypt using SHA-256 and
// SHA-512"). The work VM's root password goes to the agent only as this
// hash (01 §8.2); PVE stores a $6$ value as is (04 §4.5).

const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// SHA512CryptRounds is the default round count (no rounds= prefix).
const SHA512CryptRounds = 5000

// SHA512Crypt hashes password with a random 16-character salt.
func SHA512Crypt(password []byte) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	for i, v := range b {
		salt[i] = cryptAlphabet[int(v)%len(cryptAlphabet)]
	}
	return sha512CryptWith(password, string(salt), SHA512CryptRounds, false), nil
}

// SHA512CryptSetting hashes password with the salt and rounds of a setting
// string ("$6$salt" or "$6$rounds=N$salt"); used by tests and to verify.
func SHA512CryptSetting(password []byte, setting string) (string, error) {
	rest, ok := strings.CutPrefix(setting, "$6$")
	if !ok {
		return "", errors.New("not a $6$ setting")
	}
	rounds, custom := SHA512CryptRounds, false
	if r, ok := strings.CutPrefix(rest, "rounds="); ok {
		num, after, found := strings.Cut(r, "$")
		if !found {
			return "", errors.New("bad rounds")
		}
		n := 0
		for _, c := range num {
			if c < '0' || c > '9' {
				return "", errors.New("bad rounds")
			}
			n = n*10 + int(c-'0')
			if n > 999999999 {
				n = 999999999
			}
		}
		rounds, custom, rest = min(max(n, 1000), 999999999), true, after
	}
	salt, _, _ := strings.Cut(rest, "$")
	if len(salt) > 16 {
		salt = salt[:16]
	}
	return sha512CryptWith(password, salt, rounds, custom), nil
}

func sha512CryptWith(pw []byte, salt string, rounds int, custom bool) string {
	s := []byte(salt)
	// Digest B.
	h := sha512.New()
	h.Write(pw)
	h.Write(s)
	h.Write(pw)
	b := h.Sum(nil)
	// Digest A.
	h.Reset()
	h.Write(pw)
	h.Write(s)
	i := len(pw)
	for ; i > 64; i -= 64 {
		h.Write(b)
	}
	h.Write(b[:i])
	for i = len(pw); i > 0; i >>= 1 {
		if i&1 != 0 {
			h.Write(b)
		} else {
			h.Write(pw)
		}
	}
	a := h.Sum(nil)
	// P sequence.
	h.Reset()
	for range pw {
		h.Write(pw)
	}
	dp := h.Sum(nil)
	p := make([]byte, 0, len(pw))
	for len(p) < len(pw) {
		p = append(p, dp[:min(64, len(pw)-len(p))]...)
	}
	// S sequence.
	h.Reset()
	for range 16 + int(a[0]) {
		h.Write(s)
	}
	ds := h.Sum(nil)
	sq := make([]byte, 0, len(s))
	for len(sq) < len(s) {
		sq = append(sq, ds[:min(64, len(s)-len(sq))]...)
	}
	c := a
	for r := 0; r < rounds; r++ {
		h.Reset()
		if r&1 != 0 {
			h.Write(p)
		} else {
			h.Write(c)
		}
		if r%3 != 0 {
			h.Write(sq)
		}
		if r%7 != 0 {
			h.Write(p)
		}
		if r&1 != 0 {
			h.Write(c)
		} else {
			h.Write(p)
		}
		c = h.Sum(nil)
	}
	clear(p)
	clear(dp)

	var out strings.Builder
	out.WriteString("$6$")
	if custom {
		out.WriteString("rounds=")
		out.WriteString(itoa(rounds))
		out.WriteString("$")
	}
	out.WriteString(salt)
	out.WriteString("$")
	enc := func(b2, b1, b0 byte, n int) {
		w := uint(b2)<<16 | uint(b1)<<8 | uint(b0)
		for ; n > 0; n-- {
			out.WriteByte(cryptAlphabet[w&0x3f])
			w >>= 6
		}
	}
	for _, t := range [][3]int{{0, 21, 42}, {22, 43, 1}, {44, 2, 23}, {3, 24, 45}, {25, 46, 4}, {47, 5, 26}, {6, 27, 48},
		{28, 49, 7}, {50, 8, 29}, {9, 30, 51}, {31, 52, 10}, {53, 11, 32}, {12, 33, 54}, {34, 55, 13}, {56, 14, 35},
		{15, 36, 57}, {37, 58, 16}, {59, 17, 38}, {18, 39, 60}, {40, 61, 19}, {62, 20, 41}} {
		enc(c[t[0]], c[t[1]], c[t[2]], 4)
	}
	enc(0, 0, c[63], 2)
	return out.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
