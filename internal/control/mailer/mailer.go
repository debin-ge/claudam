// Package mailer builds the user portal's mails and hands them to the
// operator's SMTP server (12 §4). It speaks TLS from the start or STARTTLS
// and nothing in the clear, and logs in before it sends.
//
// Errors carry a fixed class and the server's three-digit code, never what
// the server said: that may quote the address or the login.
package mailer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// How the connection is encrypted.
const (
	SecurityTLS      = "tls"
	SecurityStartTLS = "starttls"
)

// Config is an SMTP account.
type Config struct {
	Host     string
	Port     int
	Security string
	Username string
	Password string
	From     string
	FromName string
}

// Classes of failure (03 §4.13).
const (
	ClassUnreachable = "Unreachable"
	ClassTimeout     = "Timeout"
	ClassTLS         = "TLSFailed"
	ClassNoStartTLS  = "NoStartTLS"
	ClassAuth        = "AuthFailed"
	ClassRefused     = "Refused"
	ClassProtocol    = "ProtocolError"
)

// Error is a mail that was not sent.
type Error struct {
	Class string
	// Code is the server's reply code; 0 when it did not reply.
	Code int
}

func (e *Error) Error() string {
	if e.Code == 0 {
		return "mail not sent: " + e.Class
	}
	return fmt.Sprintf("mail not sent: %s (%d)", e.Class, e.Code)
}

// ErrNotConfigured: there is no SMTP account to send with.
var ErrNotConfigured = errors.New("no SMTP account is configured")

// DefaultTimeout bounds one mail, from connecting to the server's receipt.
const DefaultTimeout = 30 * time.Second

// Sender sends mails, one connection at a time.
type Sender struct {
	// Roots verifies the server; nil: the system's.
	Roots *x509.CertPool
	// Timeout for one mail; 0: DefaultTimeout.
	Timeout time.Duration

	once sync.Once
	slot chan struct{}
}

// Send hands one mail to the server and returns once the server took it.
// A failure to do so is an *Error.
func (s *Sender) Send(ctx context.Context, cfg Config, m Mail) error {
	msg, err := build(cfg, m, time.Now())
	if err != nil {
		return err
	}
	if cfg.Port == 25 || (cfg.Security != SecurityTLS && cfg.Security != SecurityStartTLS) {
		return errors.New("mail goes over tls or starttls, and not to port 25")
	}
	s.once.Do(func() { s.slot = make(chan struct{}, 1) })
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	case <-ctx.Done():
		return &Error{Class: ClassTimeout}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return classify(ctx, err, ClassUnreachable)
	}
	defer func() { _ = conn.Close() }()
	// net/smtp takes no context: end its reads and writes with the socket.
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })()
	return s.talk(ctx, conn, cfg, m.To, msg)
}

func (s *Sender) talk(ctx context.Context, conn net.Conn, cfg Config, to string, msg []byte) error {
	tlsConfig := &tls.Config{ServerName: cfg.Host, RootCAs: s.Roots, MinVersion: tls.VersionTLS12}
	if cfg.Security == SecurityTLS {
		tc := tls.Client(conn, tlsConfig)
		if err := tc.HandshakeContext(ctx); err != nil {
			return classify(ctx, err, ClassTLS)
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	if err := c.Hello(domainOf(cfg.From)); err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	if cfg.Security == SecurityStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return &Error{Class: ClassNoStartTLS}
		}
		if err := c.StartTLS(tlsConfig); err != nil {
			return classify(ctx, err, ClassTLS)
		}
	}
	auth, ok := chooseAuth(c, cfg)
	if !ok {
		return &Error{Class: ClassAuth}
	}
	if err := c.Auth(auth); err != nil {
		return classify(ctx, err, ClassAuth)
	}
	if err := c.Mail(cfg.From); err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	if err := c.Rcpt(to); err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	w, err := c.Data()
	if err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	if _, err := w.Write(msg); err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	if err := w.Close(); err != nil {
		return classify(ctx, err, ClassProtocol)
	}
	// The server has the mail; how the goodbye goes does not matter.
	_ = c.Quit()
	return nil
}

// classify names a failure. stage is the class of a failure that is
// neither a reply of the server nor the time running out.
func classify(ctx context.Context, err error, stage string) error {
	var reply *textproto.Error
	if errors.As(err, &reply) {
		class := stage
		if stage != ClassAuth {
			class = ClassRefused
		}
		return &Error{Class: class, Code: reply.Code}
	}
	var ne net.Error
	if ctx.Err() != nil || (errors.As(err, &ne) && ne.Timeout()) {
		return &Error{Class: ClassTimeout}
	}
	return &Error{Class: stage}
}

// chooseAuth takes PLAIN, or LOGIN where the server offers only that.
func chooseAuth(c *smtp.Client, cfg Config) (smtp.Auth, bool) {
	_, offered := c.Extension("AUTH")
	methods := strings.Fields(strings.ToUpper(offered))
	switch {
	case slices.Contains(methods, "PLAIN"):
		return smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host), true
	case slices.Contains(methods, "LOGIN"):
		return &loginAuth{username: cfg.Username, password: cfg.Password}, true
	}
	return nil, false
}

// loginAuth is AUTH LOGIN: the server asks twice, for the name and then for
// the password. Servers word the questions differently, so only the order
// counts.
type loginAuth struct {
	username, password string
	asked              int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("not encrypted")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(_ []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.asked++
	switch a.asked {
	case 1:
		return []byte(a.username), nil
	case 2:
		return []byte(a.password), nil
	}
	return nil, errors.New("asked for more than a name and a password")
}
