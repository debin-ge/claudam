package mailer

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Mail is one mail to one person: plain text, lines ending in \n.
type Mail struct {
	To, Subject, Text string
}

const maxAddress = 254

// ParseAddress takes one plain address, as it is typed in a form: ASCII,
// no display name, no list (12 §3.1). It goes into a mail header later.
func ParseAddress(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > maxAddress {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if v[i] <= ' ' || v[i] >= 0x7f {
			return "", false
		}
	}
	a, err := mail.ParseAddress(v)
	if err != nil || a.Name != "" || a.Address != v {
		return "", false
	}
	domain := domainOf(v)
	if !strings.Contains(domain, ".") || strings.ContainsAny(domain, "[]") {
		return "", false
	}
	return v, true
}

func domainOf(address string) string { return address[strings.LastIndex(address, "@")+1:] }

// oneLine reports whether v can be the value of a header once encoded.
func oneLine(v string) bool {
	return utf8.ValidString(v) && strings.IndexFunc(v, unicode.IsControl) < 0
}

// build writes the message as it goes over the wire.
func build(cfg Config, m Mail, now time.Time) ([]byte, error) {
	if to, ok := ParseAddress(m.To); !ok || to != m.To {
		return nil, errors.New("the recipient is not one plain address")
	}
	if !oneLine(m.Subject) || !oneLine(cfg.FromName) {
		return nil, errors.New("a header has control characters in it")
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	header := func(name, value string) { b.WriteString(name + ":" + fold(len(name)+1, value) + "\r\n") }
	header("From", (&mail.Address{Name: cfg.FromName, Address: cfg.From}).String())
	header("To", (&mail.Address{Address: m.To}).String())
	header("Subject", mime.BEncoding.Encode("utf-8", m.Subject))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id)+"@"+domainOf(cfg.From)+">")
	header("Auto-Submitted", "auto-generated")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	w := quotedprintable.NewWriter(&b)
	if _, err := w.Write([]byte(m.Text)); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// maxHeaderLine is the longest line with an encoded word in it (RFC 2047
// section 2).
const maxHeaderLine = 76

// fold breaks a header between its words where a line gets too long; used
// is what the name takes on the first one.
func fold(used int, value string) string {
	var b strings.Builder
	for _, word := range strings.Split(value, " ") {
		if used+1+len(word) > maxHeaderLine {
			b.WriteString("\r\n")
			used = 0
		}
		b.WriteString(" " + word)
		used += 1 + len(word)
	}
	return b.String()
}
