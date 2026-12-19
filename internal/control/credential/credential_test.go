package credential

import (
	"encoding/base32"
	"net/url"
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, the SHA1 rows: the secret is the ASCII string
// "12345678901234567890" and the codes there have 8 digits; 6 digits are
// the same value modulo 10^6, so the last six.
func TestRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, v := range []struct {
		unix int64
		code string
	}{
		{59, "94287082"}, {1111111109, "07081804"}, {1111111111, "14050471"},
		{1234567890, "89005924"}, {2000000000, "69279037"}, {20000000000, "65353130"},
	} {
		now := time.Unix(v.unix, 0)
		want := v.code[2:]
		if got := Code(secret, Step(now)); got != want {
			t.Errorf("T=%d: %s, want %s", v.unix, got, want)
		}
		if step, ok := Match(secret, want, now, 0); !ok || step != Step(now) {
			t.Errorf("T=%d: Match %d %v", v.unix, step, ok)
		}
	}
}

// One step either way is taken, two are not; a step not later than the
// last used one is never taken again (03 §4.9).
func TestMatchWindowAndReplay(t *testing.T) {
	secret, err := NewSecret()
	if err != nil || len(secret) != 20 {
		t.Fatalf("secret %d %v", len(secret), err)
	}
	now := time.Unix(1_800_000_015, 0)
	cur := Step(now)
	for d := int64(-3); d <= 3; d++ {
		code := Code(secret, cur+d)
		step, ok := Match(secret, code, now, 0)
		want := d >= -1 && d <= 1
		if ok != want || (ok && step != cur+d) {
			t.Errorf("offset %d: %d %v", d, step, ok)
		}
	}
	code := Code(secret, cur)
	if _, ok := Match(secret, code, now, cur); ok {
		t.Fatal("the step already used was taken again")
	}
	if _, ok := Match(secret, code, now, cur-1); !ok {
		t.Fatal("a later step was refused")
	}
	// The next code after one from the future step is refused too.
	if _, ok := Match(secret, Code(secret, cur), now, cur+1); ok {
		t.Fatal("a step before the last used one was taken")
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", " 123456", "１２３４５６", strings.Repeat("9", 6)} {
		if bad == Code(secret, cur) || bad == Code(secret, cur-1) || bad == Code(secret, cur+1) {
			continue
		}
		if _, ok := Match(secret, bad, now, 0); ok {
			t.Errorf("%q matched", bad)
		}
	}
}

// The hash is argon2id with m=65536, t=3, p=1 in the PHC format (06 M12
// "密码").
func TestHashFormat(t *testing.T) {
	h, err := Hash("correct horse battery", Default)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" || parts[3] != "m=65536,t=3,p=1" {
		t.Fatalf("hash %s", h)
	}
	if len(parts[4]) != 22 || len(parts[5]) != 43 { // 16 and 32 bytes, unpadded base64
		t.Fatalf("salt or key length in %s", h)
	}
	if p, err := ParamsOf(h); err != nil || p != Default {
		t.Fatalf("params %+v %v", p, err)
	}
	for pw, want := range map[string]bool{"correct horse battery": true, "correct horse batterY": false, "": false} {
		if ok, err := Verify(h, pw); err != nil || ok != want {
			t.Errorf("%q: %v %v", pw, ok, err)
		}
	}
	h2, _ := Hash("correct horse battery", Default)
	if h2 == h {
		t.Fatal("same salt twice")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=65536,t=3,p=1$c2FsdA$a2V5", "$argon2id$v=18$m=65536,t=3,p=1$c2FsdA$a2V5",
		"$argon2id$v=19$m=0,t=3,p=1$c2FsdA$a2V5", "$argon2id$v=19$m=65536,t=3,p=1,x=1$c2FsdA$a2V5", "$argon2id$v=19$m=65536,t=3,p=1$$a2V5",
		"$argon2id$v=19$m=65536,t=3,p=1$c2FsdA$"} {
		if _, err := Verify(bad, "x"); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	d, err := Dummy(Default)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := ParamsOf(d); p != Default {
		t.Fatalf("dummy params %+v", p)
	}
}

func TestCheckPassword(t *testing.T) {
	for pw, want := range map[string]error{
		"elevenchars": ErrPasswordShort, "twelve chars": nil, "密码密码密码密码密码密码": nil, "密码密码密码密码密码密": ErrPasswordShort,
		strings.Repeat("a", 1024): nil, strings.Repeat("a", 1025): ErrPasswordLong, strings.Repeat("密", 342): ErrPasswordLong,
	} {
		if got := CheckPassword(pw); got != want {
			t.Errorf("%d bytes: %v, want %v", len(pw), got, want)
		}
	}
}

// The link is word for word the one of 03 §4.9.
func TestOTPAuthURI(t *testing.T) {
	secret := []byte("12345678901234567890")
	got := OTPAuthURI(secret)
	want := "otpauth://totp/claudam:admin?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=claudam&algorithm=SHA1&digits=6&period=30"
	if got != want {
		t.Fatalf("%s", got)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil || string(dec) != string(secret) {
		t.Fatalf("secret %q %v", dec, err)
	}
}
