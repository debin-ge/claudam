// Package fakesmtp is an SMTP server for the user portal's tests (12 §10):
// it speaks TLS or STARTTLS with a certificate of its own CA, takes one
// login, keeps the mails, and can be told to misbehave.
package fakesmtp

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

// Username and Password are the login the server takes.
const (
	Username = "mailer@claudam.example"
	Password = "fake-smtp-password-not-real"
)

// Behaviour is what the server does; the zero value is a good one that
// offers PLAIN and LOGIN.
type Behaviour struct {
	// NoStartTLS does not offer it.
	NoStartTLS bool
	// Auth lists the methods offered ("PLAIN LOGIN" when empty).
	Auth string
	// Refuse answers a command (MAIL, RCPT, DATA, or "." for the end of
	// the mail) with a line such as "550 no such user".
	Refuse map[string]string
	// Hang reads and never answers.
	Hang bool
	// Garbage greets with something that is not SMTP.
	Garbage bool
}

// Message is a mail the server took.
type Message struct {
	From, To string
	Raw      []byte
	// Method is how the client logged in.
	Method string
}

// Server listens on 127.0.0.1.
type Server struct {
	Port int
	// Roots holds the server's CA; its certificate is for 127.0.0.1.
	Roots *x509.CertPool

	t    testing.TB
	ln   net.Listener
	tls  *tls.Config
	impl bool // TLS from the start

	mu       sync.Mutex
	b        Behaviour
	mails    []Message
	sessions int
	open     int
	most     int
}

// New starts a server; security is "tls" or "starttls".
func New(t testing.TB, security string) *Server {
	t.Helper()
	cert, roots := certificate(t, "127.0.0.1")
	s := &Server{t: t, Roots: roots, tls: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, impl: security == "tls"}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.ln = ln
	s.Port = ln.Addr().(*net.TCPAddr).Port
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

// UseCertificateFor makes the server present a certificate for another
// address.
func (s *Server) UseCertificateFor(ip string) {
	cert, _ := certificate(s.t, ip)
	s.mu.Lock()
	s.tls = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.mu.Unlock()
}

// Behave changes what the server does from the next connection on.
func (s *Server) Behave(b Behaviour) {
	s.mu.Lock()
	s.b = b
	s.mu.Unlock()
}

// Mails returns the mails taken so far.
func (s *Server) Mails() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.mails...)
}

// Take returns the mails taken so far and forgets them.
func (s *Server) Take() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.mails
	s.mails = nil
	return m
}

// Sessions is how many connections came, and the most at one time.
func (s *Server) Sessions() (all, atOnce int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions, s.most
}

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	s.mu.Lock()
	b, cfg := s.b, s.tls
	s.sessions++
	s.open++
	s.most = max(s.most, s.open)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.open--
		s.mu.Unlock()
	}()
	if b.Auth == "" {
		b.Auth = "PLAIN LOGIN"
	}
	if b.Hang {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	secure := s.impl
	if secure {
		tc := tls.Server(conn, cfg)
		if tc.Handshake() != nil {
			return
		}
		conn = tc
	}
	r := bufio.NewReader(conn)
	say := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
	ask := func(prompt string) string {
		say("334 " + base64.StdEncoding.EncodeToString([]byte(prompt)))
		l, _ := r.ReadString('\n')
		v, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(l))
		return string(v)
	}
	if b.Garbage {
		say("HTTP/1.1 400 Bad Request")
		return
	}
	say("220 fake ESMTP")
	var from, to, method string
	refused := func(cmd string) bool {
		if l := b.Refuse[cmd]; l != "" {
			say(l)
			return true
		}
		return false
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, arg, _ := strings.Cut(line, " ")
		switch verb = strings.ToUpper(verb); verb {
		case "EHLO", "HELO":
			say("250-fake")
			if !secure && !b.NoStartTLS {
				say("250-STARTTLS")
			}
			if secure {
				say("250-AUTH " + b.Auth)
			}
			say("250 8BITMIME")
		case "STARTTLS":
			if secure || b.NoStartTLS {
				say("502 no")
				continue
			}
			say("220 go on")
			tc := tls.Server(conn, cfg)
			if tc.Handshake() != nil {
				return
			}
			conn, secure = tc, true
			r = bufio.NewReader(conn)
		case "AUTH":
			if !secure {
				say("538 encryption required")
				continue
			}
			name, initial, _ := strings.Cut(arg, " ")
			var user, pass string
			switch strings.ToUpper(name) {
			case "PLAIN":
				v, _ := base64.StdEncoding.DecodeString(initial)
				if p := strings.Split(string(v), "\x00"); len(p) == 3 {
					user, pass = p[1], p[2]
				}
			case "LOGIN":
				user = ask("Username:")
				pass = ask("Password:")
			}
			if user != Username || pass != Password {
				say("535 5.7.8 login of " + user + " refused")
				continue
			}
			method = strings.ToUpper(name)
			say("235 welcome")
		case "MAIL", "RCPT":
			if method == "" {
				say("530 log in first")
				continue
			}
			if refused(verb) {
				continue
			}
			_, addr, _ := strings.Cut(arg, "<")
			addr, _, _ = strings.Cut(addr, ">")
			if verb == "MAIL" {
				from = addr
			} else {
				to = addr
			}
			say("250 ok")
		case "DATA":
			if refused(verb) {
				continue
			}
			say("354 go on")
			var raw bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				raw.WriteString(strings.TrimPrefix(l, "."))
			}
			if refused(".") {
				continue
			}
			s.mu.Lock()
			s.mails = append(s.mails, Message{From: from, To: to, Raw: raw.Bytes(), Method: method})
			s.mu.Unlock()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// Parse reads the headers and the decoded text of a mail.
func (m Message) Parse(t testing.TB) (h mail.Header, subject, text string) {
	t.Helper()
	p, err := mail.ReadMessage(bytes.NewReader(m.Raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, err = new(mime.WordDecoder).DecodeHeader(p.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(quotedprintable.NewReader(p.Body))
	if err != nil {
		t.Fatal(err)
	}
	return p.Header, subject, strings.ReplaceAll(string(b), "\r\n", "\n")
}

func certificate(t testing.TB, ip string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	fatal := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	fatal(err)
	from, to := time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake SMTP CA"}, NotBefore: from, NotAfter: to,
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	fatal(err)
	caCert, err := x509.ParseCertificate(caDER)
	fatal(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	fatal(err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "fake SMTP"}, NotBefore: from, NotAfter: to,
		IPAddresses: []net.IP{net.ParseIP(ip)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	fatal(err)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// Addr is "127.0.0.1:port".
func (s *Server) Addr() string { return fmt.Sprintf("127.0.0.1:%d", s.Port) }
