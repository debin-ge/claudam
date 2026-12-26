package googleid

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"claudam/test/fakegoogle"
)

var now = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func token(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"
}

func good(change map[string]any) map[string]any {
	c := map[string]any{"iss": "https://accounts.google.com", "aud": "client", "sub": "1234", "exp": now.Add(time.Minute).Unix(), "nonce": "n",
		"email": "ann" + "@example.com", "email_verified": true}
	for k, v := range change {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

func TestCheck(t *testing.T) {
	nonce := sha256.Sum256([]byte("n"))
	gmail, ann := "Ann"+"@Gmail.com", "ann"+"@example.com"
	for name, c := range map[string]struct {
		change map[string]any
		want   Identity
	}{
		"address of another provider": {nil, Identity{Subject: "1234", Email: ann}},
		"short issuer":                {map[string]any{"iss": "accounts.google.com"}, Identity{Subject: "1234", Email: ann}},
		"verified as a string":        {map[string]any{"email_verified": "true"}, Identity{Subject: "1234", Email: ann}},
		"workspace":                   {map[string]any{"hd": "example.com"}, Identity{Subject: "1234", Email: ann, Authoritative: true}},
		"gmail":                       {map[string]any{"email": gmail}, Identity{Subject: "1234", Email: gmail, Authoritative: true}},
		"not verified":                {map[string]any{"email_verified": false, "hd": "example.com"}, Identity{Subject: "1234"}},
		"not verified, a string":      {map[string]any{"email_verified": "false"}, Identity{Subject: "1234"}},
		"nothing about it":            {map[string]any{"email_verified": nil}, Identity{Subject: "1234"}},
		"gmail, not verified":         {map[string]any{"email": gmail, "email_verified": false}, Identity{Subject: "1234"}},
		"no address":                  {map[string]any{"email": nil}, Identity{Subject: "1234"}},
		"looks like gmail":            {map[string]any{"email": "ann" + "@notgmail.com"}, Identity{Subject: "1234", Email: "ann" + "@notgmail.com"}},
	} {
		if got, err := Check(token(good(c.change)), "client", nonce[:], now); err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, change := range map[string]map[string]any{
		"issuer": {"iss": "https://accounts.google.com.example.com"}, "no issuer": {"iss": nil}, "client": {"aud": "other"}, "list of clients": {"aud": []string{"client"}},
		"expired": {"exp": now.Unix()}, "no expiry": {"exp": nil}, "nonce": {"nonce": "m"}, "no nonce": {"nonce": nil}, "nobody": {"sub": nil},
		"long subject": {"sub": strings.Repeat("1", 256)},
	} {
		if got, err := Check(token(good(change)), "client", nonce[:], now); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
	for _, bad := range []string{"", "a.b", "a.%%%.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("[]")) + ".c"} {
		if _, err := Check(bad, "client", nonce[:], now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := Check(token(good(map[string]any{"aud": ""})), "", nonce[:], now); err == nil {
		t.Error("accepted without a client")
	}
}

// Failures name neither the code nor the secret, whatever Google writes.
func TestExchange(t *testing.T) {
	g := fakegoogle.New(t, func() time.Time { return now })
	e := Endpoints{Auth: g.AuthURL(), Token: g.TokenURL()}
	redirect := "https://claudam.example/api/user/v1/google/callback"
	signIn := func() Grant {
		u := g.SignIn(e.URL(Request{ClientID: fakegoogle.ClientID, RedirectURI: redirect, State: strings.Repeat("s", 43), Nonce: strings.Repeat("n", 43), Verifier: "the verifier"}),
			map[string]any{"sub": "1"})
		return Grant{ClientID: fakegoogle.ClientID, RedirectURI: redirect, Code: u.Query().Get("code"), Verifier: "the verifier"}
	}
	if tok, err := e.Exchange(t.Context(), signIn(), fakegoogle.ClientSecret); err != nil || strings.Count(tok, ".") != 2 {
		t.Fatalf("%q %v", tok, err)
	}
	fails := func(name, want string, ctx context.Context, grant Grant, secret string) {
		t.Helper()
		_, err := e.Exchange(ctx, grant, secret)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), grant.Code) || strings.Contains(err.Error(), secret) ||
			strings.Contains(err.Error(), "about") {
			t.Errorf("%s: %v", name, err)
		}
	}
	x := signIn()
	x.Verifier = "another"
	fails("verifier", "400 invalid_grant", t.Context(), x, fakegoogle.ClientSecret)
	fails("secret", "400 invalid_client", t.Context(), signIn(), "not-the-secret")
	x = signIn()
	x.RedirectURI += "x"
	fails("redirect", "400 invalid_grant", t.Context(), x, fakegoogle.ClientSecret)

	elsewhere := 0
	other := fakegoogle.New(t, time.Now)
	other.Answer(func(w http.ResponseWriter) bool { elsewhere++; return false })
	for name, c := range map[string]struct {
		want  string
		write func(w http.ResponseWriter)
	}{
		"a page":       {"no ID token", func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>about")) }},
		"no token":     {"no ID token", func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"access_token":"about"}`)) }},
		"unknown word": {"answered 500", func(w http.ResponseWriter) { w.WriteHeader(500); _, _ = w.Write([]byte(`{"error":"about you"}`)) }},
		"too long":     {"unreadable", func(w http.ResponseWriter) { _, _ = w.Write([]byte(strings.Repeat(" ", maxAnswer+1))) }},
		"redirect": {"answered 307", func(w http.ResponseWriter) {
			w.Header().Set("Location", other.TokenURL())
			w.WriteHeader(http.StatusTemporaryRedirect)
		}},
	} {
		g.Answer(func(w http.ResponseWriter) bool { c.write(w); return true })
		fails(name, c.want, t.Context(), signIn(), fakegoogle.ClientSecret)
	}
	if elsewhere != 0 {
		t.Error("the form followed a redirect")
	}
	release := make(chan struct{})
	defer close(release)
	g.Answer(func(http.ResponseWriter) bool { <-release; return true })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	fails("silence", "in time", ctx, Grant{Code: "the-code"}, fakegoogle.ClientSecret)
	e.Token = "http://127.0.0.1:1/token"
	fails("nobody there", "cannot be reached", t.Context(), Grant{Code: "the-code"}, fakegoogle.ClientSecret)
}

func TestRealEndpoints(t *testing.T) {
	u, err := url.Parse(Endpoints{}.URL(Request{ClientID: "c"}))
	if err != nil || u.Scheme != "https" || u.Host != "accounts.google.com" || (Endpoints{}).token() != "https://oauth2.googleapis.com/token" {
		t.Fatalf("%v %v", u, err)
	}
}
