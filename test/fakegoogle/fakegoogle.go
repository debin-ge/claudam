// Package fakegoogle stands in for Google sign-in in the user portal's
// tests (12 §10): it hands out authorization codes for whoever the test
// says is signed in, and trades them for ID tokens the way Google does,
// with the PKCE check.
package fakegoogle

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"
)

// The client the fake knows.
const (
	ClientID     = "1234567890-fake.apps.googleusercontent.com"
	ClientSecret = "fake-google-client-secret-not-real"
)

// Server is a fake Google.
type Server struct {
	URL string

	t   testing.TB
	srv *httptest.Server
	now func() time.Time

	mu       sync.Mutex
	codes    map[string]grant
	people   []map[string]any
	issued   []string
	change   func(claims map[string]any)
	answer   func(w http.ResponseWriter) bool
	requests int
}

type grant struct {
	claims                 map[string]any
	challenge, redirectURI string
}

// New starts the fake; now is its clock.
func New(t testing.TB, now func() time.Time) *Server {
	s := &Server{t: t, now: now, codes: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", s.token)
	mux.HandleFunc("GET /auth", s.page)
	mux.HandleFunc("POST /auth", s.choose)
	s.srv = httptest.NewServer(mux)
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

func (s *Server) AuthURL() string  { return s.URL + "/auth" }
func (s *Server) TokenURL() string { return s.URL + "/token" }

// Change edits the claims of the tokens from now on; nil: leaves them.
func (s *Server) Change(f func(claims map[string]any)) {
	s.mu.Lock()
	s.change = f
	s.mu.Unlock()
}

// Answer replaces the token endpoint's answer when f returns true.
func (s *Server) Answer(f func(w http.ResponseWriter) bool) {
	s.mu.Lock()
	s.answer = f
	s.mu.Unlock()
}

// Requests counts the calls to the token endpoint.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Secrets lists every code and token handed out.
func (s *Server) Secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.issued...)
}

// SignIn is a person choosing an account on Google's page: it checks the
// address the portal sent the browser to and returns the query of the
// callback. claims are sub, email and so on.
func (s *Server) SignIn(authURL string, claims map[string]any) (callback *url.URL) {
	s.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		s.t.Fatal(err)
	}
	callback, err = s.signIn(u.Query(), claims)
	if err != nil {
		s.t.Fatal(err)
	}
	return callback
}

// Offer puts another account on the page at /auth, for a test with a
// browser; the button has its email.
func (s *Server) Offer(claims map[string]any) {
	s.mu.Lock()
	s.people = append(s.people, claims)
	s.mu.Unlock()
}

var chooser = template.Must(template.New("").Parse(`<!doctype html><meta charset="utf-8"><title>Fake Google</title>
<h1>Choose an account</h1>
<form method="post">
{{range $i, $p := .}}<p><button name="who" value="{{$i}}">{{$p.email}}</button></p>
{{end}}<p><button name="who" value="">Cancel</button></p>
</form>
`))

// page is Google's list of accounts.
func (s *Server) page(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = chooser.Execute(w, s.people)
}

// choose sends the browser back to the portal, as Google does after its own
// page: a redirect from another site.
func (s *Server) choose(w http.ResponseWriter, r *http.Request) {
	q, who := r.URL.Query(), r.PostFormValue("who")
	var back *url.URL
	var err error
	if who == "" {
		if back, err = url.Parse(q.Get("redirect_uri")); err == nil {
			back.RawQuery = url.Values{"state": {q.Get("state")}, "error": {"access_denied"}}.Encode()
		}
	} else {
		var i int
		if i, err = strconv.Atoi(who); err == nil {
			s.mu.Lock()
			claims := s.people[i]
			s.mu.Unlock()
			back, err = s.signIn(q, claims)
		}
	}
	if err != nil {
		s.t.Error(err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (s *Server) signIn(q url.Values, claims map[string]any) (*url.URL, error) {
	for k, want := range map[string]string{"client_id": ClientID, "response_type": "code", "scope": "openid email", "prompt": "select_account",
		"code_challenge_method": "S256"} {
		if q.Get(k) != want {
			return nil, fmt.Errorf("%s is %q in the address to Google", k, q.Get(k))
		}
	}
	for _, k := range []string{"state", "nonce", "code_challenge", "redirect_uri"} {
		if len(q.Get(k)) < 20 {
			return nil, fmt.Errorf("%s is %q in the address to Google", k, q.Get(k))
		}
	}
	all := map[string]any{"iss": "https://accounts.google.com", "aud": ClientID, "exp": s.now().Add(time.Hour).Unix(), "iat": s.now().Unix(),
		"nonce": q.Get("nonce")}
	for k, v := range claims {
		all[k] = v
	}
	code := "4/" + random()
	s.mu.Lock()
	s.codes[code] = grant{claims: all, challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri")}
	s.issued = append(s.issued, code)
	s.mu.Unlock()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		return nil, err
	}
	back.RawQuery = url.Values{"state": {q.Get("state")}, "code": {code}, "scope": {"email openid"}, "prompt": {"none"}}.Encode()
	return back, nil
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	if s.answer != nil && s.answer(w) {
		return
	}
	fail := func(word string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": word, "error_description": "about " + r.PostFormValue("code")})
	}
	g, ok := s.codes[r.PostFormValue("code")]
	delete(s.codes, r.PostFormValue("code"))
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	switch {
	case r.PostFormValue("client_id") != ClientID || r.PostFormValue("client_secret") != ClientSecret:
		fail("invalid_client")
		return
	case r.PostFormValue("grant_type") != "authorization_code":
		fail("unsupported_grant_type")
		return
	case !ok || g.redirectURI != r.PostFormValue("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
		fail("invalid_grant")
		return
	}
	if s.change != nil {
		s.change(g.claims)
	}
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	token, access := enc(map[string]string{"alg": "RS256"})+"."+enc(g.claims)+"."+random(), "ya29."+random()
	s.issued = append(s.issued, token, access)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "expires_in": 3599, "scope": "openid email", "token_type": "Bearer", "id_token": token})
}

func random() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
