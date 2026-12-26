// Package googleid is the part of Google sign-in that talks to Google (12
// §3.4, 07 §2.37): the address to send the browser to, the exchange of the
// authorization code, and the checks on the ID token that comes back.
//
// The token comes straight from Google's endpoint over TLS, so its
// signature is not checked (OpenID Connect Core, "ID Token Validation").
// Errors never hold the code, a token or the client secret.
package googleid

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	authEndpoint  = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenEndpoint = "https://oauth2.googleapis.com/token"

	// exchangeTimeout bounds the call to Google (12 §3.4).
	exchangeTimeout = 10 * time.Second
	maxAnswer       = 64 << 10
)

// ErrNotConfigured: there is no Google client, or another one than the
// login started with.
var ErrNotConfigured = errors.New("google login is not configured")

// Endpoints of Google. The zero value is the real ones; tests have others.
type Endpoints struct {
	Auth, Token string
	HTTP        *http.Client
}

func (e Endpoints) auth() string {
	if e.Auth != "" {
		return e.Auth
	}
	return authEndpoint
}

func (e Endpoints) token() string {
	if e.Token != "" {
		return e.Token
	}
	return tokenEndpoint
}

// Request is one login on its way to Google.
type Request struct {
	ClientID, RedirectURI  string
	State, Nonce, Verifier string
}

// URL is where the browser goes to sign in with Google.
func (e Endpoints) URL(r Request) string {
	sum := sha256.Sum256([]byte(r.Verifier))
	q := url.Values{
		"client_id": {r.ClientID}, "redirect_uri": {r.RedirectURI}, "response_type": {"code"}, "scope": {"openid email"},
		"state": {r.State}, "nonce": {r.Nonce}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	return e.auth() + "?" + q.Encode()
}

// Grant is what the callback brought, with what was kept for it.
type Grant struct {
	ClientID, RedirectURI, Code, Verifier string
}

// oauthErrors are the words of RFC 6749 section 5.2 and Google's own that
// may go into an error; any other answer stays unnamed.
var oauthErrors = []string{"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "redirect_uri_mismatch"}

// Exchange trades the code for the ID token.
func (e Endpoints) Exchange(ctx context.Context, g Grant, secret string) (idToken string, err error) {
	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {g.Code}, "client_id": {g.ClientID}, "client_secret": {secret},
		"redirect_uri": {g.RedirectURI}, "code_verifier": {g.Verifier}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.token(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("google: bad token endpoint")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := http.Client{}
	if e.HTTP != nil {
		client = *e.HTTP
	}
	// The form goes to the one endpoint, not where an answer points.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("google: no answer in time")
		}
		return "", errors.New("google: cannot be reached")
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil || len(b) > maxAnswer {
		return "", errors.New("google: unreadable answer")
	}
	var answer struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	jsonErr := json.Unmarshal(b, &answer)
	if res.StatusCode != http.StatusOK {
		if jsonErr == nil && slices.Contains(oauthErrors, answer.Error) {
			return "", fmt.Errorf("google: answered %d %s", res.StatusCode, answer.Error)
		}
		return "", fmt.Errorf("google: answered %d", res.StatusCode)
	}
	if jsonErr != nil || answer.IDToken == "" {
		return "", errors.New("google: no ID token in the answer")
	}
	return answer.IDToken, nil
}

// Identity is who Google says signed in.
type Identity struct {
	// Subject identifies the Google account; nothing else does.
	Subject string
	// Email is empty unless Google verified it.
	Email string
	// Authoritative: Google itself decides whose the address is, so it
	// needs no further proof.
	Authoritative bool
}

// Check reads an ID token and checks that it is for this client and this
// login. now is the wall clock, which is what exp is given in; replays are
// kept out by the one-time state and nonce.
func Check(idToken, clientID string, nonceSHA256 []byte, now time.Time) (Identity, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return Identity{}, errors.New("google: the ID token is malformed")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Identity{}, errors.New("google: the ID token is malformed")
	}
	var c struct {
		Iss           string   `json:"iss"`
		Aud           string   `json:"aud"`
		Sub           string   `json:"sub"`
		Exp           int64    `json:"exp"`
		Nonce         string   `json:"nonce"`
		Email         string   `json:"email"`
		EmailVerified verified `json:"email_verified"`
		HD            string   `json:"hd"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return Identity{}, errors.New("google: the ID token is malformed")
	}
	nonce := sha256.Sum256([]byte(c.Nonce))
	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return Identity{}, errors.New("google: the ID token has another issuer")
	case clientID == "" || c.Aud != clientID:
		return Identity{}, errors.New("google: the ID token is for another client")
	case !now.Before(time.Unix(c.Exp, 0)):
		return Identity{}, errors.New("google: the ID token has expired")
	case subtle.ConstantTimeCompare(nonce[:], nonceSHA256) != 1:
		return Identity{}, errors.New("google: the ID token is for another login")
	case c.Sub == "" || len(c.Sub) > 255:
		return Identity{}, errors.New("google: the ID token names nobody")
	}
	id := Identity{Subject: c.Sub}
	if c.EmailVerified {
		id.Email = c.Email
		id.Authoritative = strings.HasSuffix(strings.ToLower(c.Email), "@gmail.com") || c.HD != ""
	}
	return id, nil
}

// verified is email_verified: a boolean, or the string "true".
type verified bool

func (v *verified) UnmarshalJSON(b []byte) error {
	*v = string(b) == "true" || string(b) == `"true"`
	return nil
}
