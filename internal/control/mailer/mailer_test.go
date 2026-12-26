package mailer

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/test/fakesmtp"
)

func account(s *fakesmtp.Server, security string) Config {
	return Config{Host: "127.0.0.1", Port: s.Port, Security: security, Username: fakesmtp.Username, Password: fakesmtp.Password,
		From: "no-reply@claudam.example", FromName: "claudam 平台"}
}

var letter = Mail{To: "ann@example.com", Subject: "设置密码：一个比较长的主题，长到要分成几段来编码才放得下，看看折行对不对",
	Text: "第一行\n.开头是点的一行\nhttps://claudam.example/register/complete#a-b_c=\n" + strings.Repeat("长", 400) + "\n"}

func wantClass(t *testing.T, err error, class string, code int) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Class != class || e.Code != code {
		t.Fatalf("got %v, want %s %d", err, class, code)
	}
	for _, s := range []string{fakesmtp.Password, "ann@example.com", fakesmtp.Username, "refused"} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("the error says %q: %v", s, err)
		}
	}
}

// Both encryptions and both login methods deliver the mail as written.
func TestSend(t *testing.T) {
	for _, security := range []string{SecurityTLS, SecurityStartTLS} {
		for _, method := range []string{"PLAIN", "LOGIN"} {
			srv := fakesmtp.New(t, security)
			srv.Behave(fakesmtp.Behaviour{Auth: method})
			s := &Sender{Roots: srv.Roots}
			if err := s.Send(t.Context(), account(srv, security), letter); err != nil {
				t.Fatalf("%s %s: %v", security, method, err)
			}
			mails := srv.Mails()
			if len(mails) != 1 || mails[0].To != letter.To || mails[0].From != "no-reply@claudam.example" || mails[0].Method != method {
				t.Fatalf("%s %s: %+v", security, method, mails)
			}
			h, subject, text := mails[0].Parse(t)
			if subject != letter.Subject || text != letter.Text {
				t.Errorf("subject %q, text %q", subject, text)
			}
			from, err := h.AddressList("From")
			if err != nil || len(from) != 1 || from[0].Name != "claudam 平台" || from[0].Address != "no-reply@claudam.example" {
				t.Errorf("From %v %v", from, err)
			}
			if h.Get("To") != "<ann@example.com>" || h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("Date") == "" ||
				!strings.HasSuffix(h.Get("Message-ID"), "@claudam.example>") {
				t.Errorf("headers %v", h)
			}
			for _, l := range strings.Split(string(mails[0].Raw), "\r\n") {
				if len(l) > 78 {
					t.Errorf("a line of %d characters: %s", len(l), l)
				}
			}
		}
	}
}

func TestSendFails(t *testing.T) {
	for name, c := range map[string]struct {
		security string
		b        fakesmtp.Behaviour
		change   func(*Config, *fakesmtp.Server)
		class    string
		code     int
	}{
		"no STARTTLS":         {SecurityStartTLS, fakesmtp.Behaviour{NoStartTLS: true}, nil, ClassNoStartTLS, 0},
		"wrong certificate":   {SecurityTLS, fakesmtp.Behaviour{}, func(_ *Config, s *fakesmtp.Server) { s.UseCertificateFor("127.0.0.2") }, ClassTLS, 0},
		"wrong cert STARTTLS": {SecurityStartTLS, fakesmtp.Behaviour{}, func(_ *Config, s *fakesmtp.Server) { s.UseCertificateFor("127.0.0.2") }, ClassTLS, 0},
		"wrong password":      {SecurityTLS, fakesmtp.Behaviour{}, func(c *Config, _ *fakesmtp.Server) { c.Password = "another-password" }, ClassAuth, 535},
		"wrong password LOGIN": {SecurityTLS, fakesmtp.Behaviour{Auth: "LOGIN"}, func(c *Config, _ *fakesmtp.Server) { c.Password = "another-password" },
			ClassAuth, 535},
		"unknown methods":    {SecurityTLS, fakesmtp.Behaviour{Auth: "CRAM-MD5 XOAUTH2"}, nil, ClassAuth, 0},
		"sender refused":     {SecurityTLS, fakesmtp.Behaviour{Refuse: map[string]string{"MAIL": "553 refused"}}, nil, ClassRefused, 553},
		"recipient refused":  {SecurityTLS, fakesmtp.Behaviour{Refuse: map[string]string{"RCPT": "550 ann@example.com refused"}}, nil, ClassRefused, 550},
		"content refused":    {SecurityTLS, fakesmtp.Behaviour{Refuse: map[string]string{".": "554 refused"}}, nil, ClassRefused, 554},
		"not SMTP":           {SecurityTLS, fakesmtp.Behaviour{Garbage: true}, nil, ClassProtocol, 0},
		"no answer":          {SecurityTLS, fakesmtp.Behaviour{Hang: true}, nil, ClassTimeout, 0},
		"no answer STARTTLS": {SecurityStartTLS, fakesmtp.Behaviour{Hang: true}, nil, ClassTimeout, 0},
	} {
		t.Run(name, func(t *testing.T) {
			srv := fakesmtp.New(t, c.security)
			srv.Behave(c.b)
			cfg := account(srv, c.security)
			if c.change != nil {
				c.change(&cfg, srv)
			}
			s := &Sender{Roots: srv.Roots}
			if c.class == ClassTimeout {
				s.Timeout = 300 * time.Millisecond
			}
			wantClass(t, s.Send(t.Context(), cfg, letter), c.class, c.code)
			if n := len(srv.Mails()); n != 0 {
				t.Errorf("%d mails were taken", n)
			}
		})
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	wantClass(t, (&Sender{}).Send(t.Context(), Config{Host: "127.0.0.1", Port: port, Security: SecurityTLS, From: "a@claudam.example"}, letter),
		ClassUnreachable, 0)
}

// Without the test's roots the certificate comes from nowhere.
func TestSystemRoots(t *testing.T) {
	srv := fakesmtp.New(t, SecurityTLS)
	wantClass(t, (&Sender{}).Send(t.Context(), account(srv, SecurityTLS), letter), ClassTLS, 0)
}

// Port 25, a third kind of encryption and headers with line breaks are
// refused before anything is dialled.
func TestSendRefusesInput(t *testing.T) {
	srv := fakesmtp.New(t, SecurityTLS)
	good := account(srv, SecurityTLS)
	for name, f := range map[string]func(*Config, *Mail){
		"port 25":            func(c *Config, _ *Mail) { c.Port = 25 },
		"no encryption":      func(c *Config, _ *Mail) { c.Security = "none" },
		"subject":            func(_ *Config, m *Mail) { m.Subject = "a\r\nBcc: eve@example.com" },
		"name":               func(c *Config, _ *Mail) { c.FromName = "a\nBcc: eve@example.com" },
		"recipient":          func(_ *Config, m *Mail) { m.To = "ann@example.com\r\nBcc: eve@example.com" },
		"two recipients":     func(_ *Config, m *Mail) { m.To = "ann@example.com, eve@example.com" },
		"recipient and name": func(_ *Config, m *Mail) { m.To = "Ann <ann@example.com>" },
	} {
		cfg, m := good, letter
		f(&cfg, &m)
		if err := (&Sender{Roots: srv.Roots}).Send(t.Context(), cfg, m); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if n, _ := srv.Sessions(); n != 0 {
		t.Errorf("%d connections", n)
	}
}

func TestOneConnection(t *testing.T) {
	srv := fakesmtp.New(t, SecurityTLS)
	s := &Sender{Roots: srv.Roots}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := s.Send(t.Context(), account(srv, SecurityTLS), letter); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(srv.Mails()); n != 6 {
		t.Errorf("%d mails", n)
	}
	srv.Behave(fakesmtp.Behaviour{Hang: true})
	started := make(chan struct{})
	first, stop := context.WithCancel(t.Context())
	wg.Go(func() { close(started); _ = s.Send(first, account(srv, SecurityTLS), letter) })
	<-started
	for n, _ := srv.Sessions(); n < 7; n, _ = srv.Sessions() {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	wantClass(t, s.Send(ctx, account(srv, SecurityTLS), letter), ClassTimeout, 0)
	if n, _ := srv.Sessions(); n != 7 {
		t.Errorf("a second connection was made")
	}
	stop()
	wg.Wait()
}

func TestParseAddress(t *testing.T) {
	for _, good := range []string{"ann@example.com", " ann@example.com ", "a.b+c@example.com", "ANN@Example.COM"} {
		if got, ok := ParseAddress(good); !ok || got != strings.TrimSpace(good) {
			t.Errorf("%q: %q %v", good, got, ok)
		}
	}
	for _, bad := range []string{"", "ann", "ann@", "@example.com", "ann@localhost", "ann@[192.0.2.1]", "Ann <ann@example.com>", "<ann@example.com>",
		"ann@example.com,bob@example.com", "ann@example.com\r\nBcc: x@example.com", "ann @example.com", "安@example.com", "ann@例子.com",
		strings.Repeat("a", 250) + "@example.com"} {
		if got, ok := ParseAddress(bad); ok {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}
