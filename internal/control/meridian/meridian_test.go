package meridian

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/resources/fixture"
)

// fake is a Meridian that answers what a test tells it to, in the shapes of
// 07 §2.39.
type fake struct {
	t     *testing.T
	pages map[string]func(w http.ResponseWriter, r *http.Request)
	asked atomic.Int32
	at    netip.AddrPort
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, pages: map[string]func(http.ResponseWriter, *http.Request){}}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked.Add(1)
		if r.Method != "GET" || r.URL.RawQuery != "" || len(r.Cookies()) != 0 || r.Header.Get("Authorization") != "" || !r.Close {
			t.Errorf("asked %s %s %v", r.Method, r.URL, r.Header)
		}
		if h := f.pages[r.URL.Path]; h != nil {
			h(w, r)
			return
		}
		t.Errorf("asked for %s", r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	u, _ := url.Parse(s.URL)
	f.at = netip.MustParseAddrPort(u.Host)
	return f
}

func (f *fake) says(path string, status int, body string) {
	f.pages[path] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

const (
	list   = "/profiles/list"
	quota  = "/v1/usage/quota/all"
	health = "/health"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// ms is a moment, so long from now, as Meridian writes it.
func ms(d time.Duration) int64 { return now.Add(d).UnixMilli() }

func (f *fake) read() (Subscriptions, error) {
	return (&Reader{Now: func() time.Time { return now }}).Read(context.Background(), "k", f.at)
}

func (f *fake) want(items ...string) Subscriptions {
	f.t.Helper()
	s, err := f.read()
	if err != nil {
		f.t.Fatal(err)
	}
	var got []string
	for _, i := range s.Items {
		got = append(got, i.String())
	}
	if strings.Join(got, "\n") != strings.Join(items, "\n") {
		f.t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(items, "\n"))
	}
	return s
}

func (w *Window) String() string {
	if w == nil {
		return "-"
	}
	u, r := "?", "?"
	if w.Utilization != nil {
		u = fmt.Sprint(*w.Utilization)
	}
	if w.ResetsAt != nil {
		r = w.ResetsAt.Sub(now).String()
	}
	return u + "@" + r
}

func (s Subscription) String() string {
	return fmt.Sprintf("%s|%s|%v|%s|%s|%v|%s|%s", s.ID, s.Name, s.Current, s.Plan, s.Account, s.Connected, s.FiveHour, s.SevenDay)
}

func at(name, domain string) string { return name + "@" + domain }

func TestConfigured(t *testing.T) {
	f := newFake(t)
	mail, name := at("someone.long", "mail.example"), at("work", "team.example")
	f.says(list, 200, `{"profiles":[
		{"id":"main","type":"claude-max","email":"`+mail+`","loggedIn":true,"planLabel":"Max 20x","planName":"Max","subscriptionType":"max","credentialDir":"/home/x"},
		{"id":"`+name+`","type":"claude-max","email":null,"loggedIn":true,"planLabel":null,"planName":"Pro"},
		{"id":"token","type":"oauth-token","email":null,"loggedIn":true},
		{"id":"out","type":"claude-max","email":"`+mail+`","loggedIn":false,"planLabel":"Max 5x"},
		{"id":"zero","type":"claude-max","loggedIn":true,"subscriptionType":"max"},
		{"id":"old","type":"claude-max","loggedIn":true},
		{"id":"billed","type":"api","loggedIn":true},
		{"id":"gpt","type":"chatgpt","provider":"chatgpt","email":"`+mail+`","loggedIn":true}],
		"activeProfile":"`+name+`","more":1}`)
	f.says(quota, 200, fmt.Sprintf(`{"profiles":[
		{"id":"gpt","windows":"of another kind"},
		{"id":"main","isActive":false,"type":"claude-max","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.42,"resetsAt":%d},{"type":"seven_day","utilization":1.3,"resetsAt":%d},{"type":"seven_day_opus","utilization":0.9}]},
		{"id":"`+name+`","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.5,"resetsAt":%d},{"type":"seven_day","utilization":null,"resetsAt":null}]},
		{"id":"token","windows":[],"error":"not_oauth"},
		{"id":"out","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.7}]},
		{"id":"zero","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0},{"type":"seven_day","utilization":-1,"resetsAt":-5}]},
		{"id":"old","fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.7,"resetsAt":%d}]}],
		"activeProfile":"main","asOf":%d}`,
		ms(-time.Minute), ms(time.Hour), ms(48*time.Hour), ms(-4*time.Minute), ms(-time.Second), ms(-time.Minute), ms(time.Minute), ms(-5*time.Minute), ms(time.Hour), ms(0)))
	s := f.want(
		"s1|main|false|Max 20x|s***@mail.example|true|0.42@1h0m0s|1@48h0m0s",
		"s2|w***@team.example|true|Pro||true|?@-1s|?@?",
		"s3|token|false|||true|-|-",
		"s4|out|false|Max 5x|s***@mail.example|false|-|-",
		"s5|zero|false|max||true|0@?|?@?",
		"s6|old|false|||true|?@1h0m0s|-")
	if !s.ObservedAt.Equal(now.Add(-4 * time.Minute)) {
		t.Fatalf("observed %v", s.ObservedAt)
	}
	if strings.Contains(fmt.Sprint(s.Items), "someone") {
		t.Fatal("a whole address")
	}
}

// `claude login` alone: nothing is configured, /health knows who it is.
func TestDefaultLogin(t *testing.T) {
	f := newFake(t)
	none := `{"profiles":[],"activeProfile":"default"}`
	f.says(list, 200, none)
	f.says(health, 200, `{"status":"healthy","auth":{"loggedIn":true,"email":"`+at("me", "mail.example")+`","subscriptionType":"pro","planLabel":"Pro"}}`)
	f.says(quota, 200, fmt.Sprintf(`{"profiles":[{"id":"default","isActive":true,"fetchedAt":%d,"windows":[{"type":"five_hour","utilization":0.1}]}]}`, ms(-time.Second)))
	f.want("s1|default|true|Pro|m***@mail.example|true|0.1@?|-")

	// Not logged in: no subscription, and nothing more is asked.
	f.says(health, 503, `{"status":"unhealthy","error":"Not logged in","auth":{"loggedIn":false}}`)
	delete(f.pages, quota)
	if s := f.want(); !s.ObservedAt.Equal(now) || s.Items == nil {
		t.Fatalf("%+v", s)
	}
	// Only accounts of another provider.
	gpt := `{"profiles":[{"id":"gpt","provider":"chatgpt","loggedIn":true}],"activeProfile":"gpt"}`
	f.says(list, 200, gpt)
	f.says(health, 200, `{"status":"healthy","chatgpt":{}}`)
	f.want()
	// Only an API key: not a subscription.
	f.says(list, 200, `{"profiles":[{"id":"billed","type":"api","loggedIn":true}],"activeProfile":"billed"}`)
	delete(f.pages, health)
	f.says(quota, 200, `{"profiles":[]}`)
	f.want()
}

func TestUnreadable(t *testing.T) {
	ok := `{"profiles":[{"id":"main","type":"claude-max","loggedIn":true}],"activeProfile":"main"}`
	none := `{"profiles":[],"activeProfile":"default"}`
	secret := "marker-7f3a"
	for name, set := range map[string]func(f *fake){
		"refuses": func(f *fake) { f.says(list, 401, `{}`) },
		"redirects": func(f *fake) {
			f.pages[list] = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }
		},
		"not JSON":         func(f *fake) { f.says(list, 200, `<html>`+secret) },
		"another JSON":     func(f *fake) { f.says(list, 200, `{"ok":true}`) },
		"another type":     func(f *fake) { f.says(list, 200, `{"profiles":"`+secret+`"}`) },
		"too long":         func(f *fake) { f.says(list, 200, `{"profiles":[],"x":"`+strings.Repeat("x", maxBody)+`"}`) },
		"no quota":         func(f *fake) { f.says(list, 200, ok); f.says(quota, 500, `{}`) },
		"quota is a list":  func(f *fake) { f.says(list, 200, ok); f.says(quota, 200, `[]`) },
		"no health":        func(f *fake) { f.says(list, 200, none); f.says(health, 404, ``) },
		"health of others": func(f *fake) { f.says(list, 200, none); f.says(health, 200, `{"status":"degraded"}`) },
		"breaks off": func(f *fake) {
			f.pages[list] = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				fmt.Fprint(w, "{")
			}
		},
	} {
		f := newFake(t)
		set(f)
		if s, err := f.read(); !errors.Is(err, ErrUnreadable) || s.Items != nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %+v %v", name, s, err)
		}
	}
	f := newFake(t)
	gone := httptest.NewServer(nil)
	u, _ := url.Parse(gone.URL)
	f.at = netip.MustParseAddrPort(u.Host)
	gone.Close()
	if _, err := f.read(); !errors.Is(err, ErrUnreadable) {
		t.Errorf("nobody there: %v", err)
	}
}

// The three questions together have one deadline.
func TestTimeout(t *testing.T) {
	f := newFake(t)
	slow := func(body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(150 * time.Millisecond):
				fmt.Fprint(w, body)
			}
		}
	}
	f.pages[list], f.pages[health] = slow(`{"profiles":[],"activeProfile":"default"}`), slow(`{"auth":{"loggedIn":false}}`)
	r := &Reader{Timeout: 200 * time.Millisecond}
	start := time.Now()
	if _, err := r.Read(context.Background(), "k", f.at); !errors.Is(err, ErrUnreadable) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if (&Reader{}).Timeout != 0 || defaultAll != 10*time.Second {
		t.Fatal("the default is not the ten seconds of docs/13 §6")
	}
}

// One read at a time for a tenant, and one answer for ten seconds.
func TestOnce(t *testing.T) {
	f := newFake(t)
	open := make(chan struct{})
	f.pages[list] = func(w http.ResponseWriter, _ *http.Request) {
		<-open
		fmt.Fprint(w, `{"profiles":[],"activeProfile":"default"}`)
	}
	f.says(health, 503, `{"auth":{"loggedIn":false}}`)
	var mu sync.Mutex
	at := now
	r := &Reader{Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return at }}
	advance := func(d time.Duration) { mu.Lock(); at = at.Add(d); mu.Unlock() }

	// The first to ask goes away; the others get its answer.
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan error)
	go func() { _, err := r.Read(ctx, "k", f.at); gone <- err }()
	for f.asked.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := r.Read(context.Background(), "k", f.at); err != nil {
				t.Error(err)
			}
		})
	}
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(open)
	wg.Wait()
	want := func(what string, n int32) {
		t.Helper()
		if _, err := r.Read(context.Background(), "k", f.at); err != nil || f.asked.Load() != n {
			t.Fatalf("%s: %v, %d questions, want %d", what, err, f.asked.Load(), n)
		}
	}
	want("again", 2)
	advance(fresh - time.Second)
	want("still fresh", 2)
	advance(time.Second)
	want("ten seconds later", 4)
	if _, err := r.Read(context.Background(), "other", f.at); err != nil || f.asked.Load() != 6 {
		t.Fatalf("another tenant: %v, %d", err, f.asked.Load())
	}
	advance(fresh)
	want("later", 8)
	if len(r.reads) != 1 {
		t.Fatalf("%d answers kept", len(r.reads))
	}
	// That there was none is an answer too.
	f.says(list, 500, `{}`)
	advance(fresh)
	for range 3 {
		if _, err := r.Read(context.Background(), "k", f.at); !errors.Is(err, ErrUnreadable) || f.asked.Load() != 9 {
			t.Fatalf("%v, %d", err, f.asked.Load())
		}
	}
}

func TestTexts(t *testing.T) {
	for in, want := range map[string]string{
		at("someone", "mail.example"): "s***@mail.example", at("é", "x.example"): "é***@x.example", "no address": "no address", "": "",
		"a " + at("work", "x.example") + " b": "a w***@x.example b", "@x": "@x", at("a@b", "x"): "a***@b***@x",
	} {
		if got := mask(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := short(" a\x00\u202eb\n" + strings.Repeat("长", 100)); len([]rune(got)) != maxText || !strings.HasPrefix(got, "ab长") || !strings.HasSuffix(got, "…") {
		t.Errorf("%q", got)
	}
}

func TestInstanceKey(t *testing.T) {
	d := fixture.MeridianIdentity()
	pair, err := tls.X509KeyPair([]byte(d.Cert), []byte(d.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("X-Api-Key") != d.Key {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, map[string]string{list: `{"profiles":[]}`, health: `{"auth":{"loggedIn":true}}`, quota: `{"profiles":[]}`}[r.URL.Path])
	})
	s := httptest.NewUnstartedServer(h)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	s.StartTLS()
	defer s.Close()
	at := netip.MustParseAddrPort(s.Listener.Addr().String())
	var reader Reader
	if _, err := reader.ReadWithKey(context.Background(), "tenant", at, d); err != nil || asked.Load() != 3 {
		t.Fatal("authenticated read failed", err)
	}
	bad := d
	bad.Name = "m-" + strings.Repeat("b", 48) + ".origin.invalid"
	if _, err := reader.ReadWithKey(context.Background(), "tenant", at, bad); !errors.Is(err, ErrUnreadable) || asked.Load() != 3 {
		t.Fatal("wrong identity reached HTTP")
	}
	bad = d
	bad.CA = fixture.MeridianIdentity().CA
	if _, err := reader.ReadWithKey(context.Background(), "other", at, bad); !errors.Is(err, ErrUnreadable) || asked.Load() != 3 {
		t.Fatal("wrong trust root reached HTTP")
	}
	bad = d
	bad.Key = strings.Repeat("0", 64)
	if _, err := reader.ReadWithKey(context.Background(), "bad", at, bad); !errors.Is(err, ErrUnreadable) || asked.Load() != 4 {
		t.Fatal("anonymous fallback")
	}
}
