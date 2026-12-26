// Package portalcfg keeps the user portal's settings (05 §2.7
// portal_settings): the SMTP account, the Google client and whether new
// accounts can be made. The operator changes them through the API (03
// §4.13). It seals and opens the two secrets, so the portal, which must not
// reach the master key (12 §2.2), only hands it mails to send.
package portalcfg

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/googleid"
	"claudam/internal/control/mailer"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

const (
	table        = "portal_settings"
	rowName      = "1"
	smtpPassword = "smtp_password"
)

// Settings reads and changes the row.
type Settings struct {
	DB     *pg.DB
	Vault  *vault.Vault
	Sender *mailer.Sender
	// Google is where Google is; RedirectURI the portal's callback address,
	// empty while the portal is off.
	Google      googleid.Endpoints
	RedirectURI string
	// PilotConfigured: a restricted trial is configured (09 §16.3), so
	// registration cannot be opened to everybody. PilotEnabled: its list
	// is usable.
	PilotConfigured, PilotEnabled bool
}

func invalid(field, format string, args ...any) error {
	return resources.Errf(resources.CodeSchemaInvalidValue, format, args...).WithDetail("field", field)
}

func missing(field, message string) error {
	return resources.Errf(resources.CodeSchemaMissingField, "%s", message).WithDetail("field", field)
}

// MailInput is a PUT of the SMTP account. An absent password keeps the
// stored one, as long as server and user name stay the same: otherwise
// whoever can change the server could have the password sent to theirs.
type MailInput struct {
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	Security string  `json:"security"`
	Username string  `json:"username"`
	Password *string `json:"password" claudam:"optional"`
	From     string  `json:"from"`
	FromName string  `json:"fromName" claudam:"optional"`
}

// MailTest is an account to try and the address to send to.
type MailTest struct {
	Host     string  `json:"host"`
	Port     int     `json:"port"`
	Security string  `json:"security"`
	Username string  `json:"username"`
	Password *string `json:"password" claudam:"optional"`
	From     string  `json:"from"`
	FromName string  `json:"fromName" claudam:"optional"`
	To       string  `json:"to"`
}

// Mail is the stored account as shown to the operator, without the
// password.
type Mail struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	Username    string `json:"username"`
	PasswordSet bool   `json:"passwordSet"`
	From        string `json:"from"`
	FromName    string `json:"fromName"`
}

// MailResult is what became of a test mail (03 §4.13).
type MailResult struct {
	Result string `json:"result"`
	Code   int    `json:"code,omitempty"`
}

const resultOK = "ok"

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

func plainText(v string, most int) bool {
	return utf8.ValidString(v) && utf8.RuneCountInString(v) <= most && strings.IndexFunc(v, unicode.IsControl) < 0
}

// normalize checks every field; it never echoes the password.
func (in *MailInput) normalize() error {
	in.Host = strings.ToLower(strings.TrimSpace(in.Host))
	if _, err := netip.ParseAddr(in.Host); err != nil && (len(in.Host) > 253 || !hostRe.MatchString(in.Host)) {
		return invalid("host", "host must be the name or the address of the SMTP server, without a port")
	}
	if in.Port < 1 || in.Port > 65535 {
		return invalid("port", "port must be 1 to 65535")
	}
	if in.Port == 25 {
		return invalid("port", "port 25 is for mail between servers; use 465 (tls) or 587 (starttls)")
	}
	if in.Security != mailer.SecurityTLS && in.Security != mailer.SecurityStartTLS {
		return invalid("security", "security must be tls or starttls")
	}
	if in.Username == "" || !plainText(in.Username, 254) {
		return invalid("username", "username must be 1 to 254 characters")
	}
	if in.Password != nil && (*in.Password == "" || !plainText(*in.Password, 256)) {
		return invalid("password", "password must be 1 to 256 characters")
	}
	from, ok := mailer.ParseAddress(in.From)
	if !ok {
		return invalid("from", "from must be one plain address")
	}
	in.From = from
	if in.FromName = strings.TrimSpace(in.FromName); !plainText(in.FromName, 100) {
		return invalid("fromName", "fromName must be at most 100 characters")
	}
	return nil
}

func (in *MailInput) config(password string) mailer.Config {
	return mailer.Config{Host: in.Host, Port: in.Port, Security: in.Security, Username: in.Username, Password: password, From: in.From, FromName: in.FromName}
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// stored reads the account with its password; nil when there is none.
func (s *Settings) stored(ctx context.Context, q querier, lock string) (*mailer.Config, error) {
	var c mailer.Config
	var host, security, username, from, fromName, keyID *string
	var port *int
	var ct, nonce []byte
	if err := q.QueryRow(ctx, `SELECT smtp_host, smtp_port, smtp_security, smtp_username, smtp_from, smtp_from_name, smtp_password_ct,
		smtp_password_nonce, smtp_key_id FROM portal_settings`+lock).
		Scan(&host, &port, &security, &username, &from, &fromName, &ct, &nonce, &keyID); err != nil {
		return nil, err
	}
	if host == nil || port == nil || security == nil || username == nil || from == nil || keyID == nil {
		return nil, nil
	}
	password, err := secrets.OpenField(s.Vault, table, rowName, smtpPassword, ct, nonce, *keyID)
	if err != nil {
		return nil, fmt.Errorf("opening the stored SMTP password: %w", err)
	}
	c = mailer.Config{Host: *host, Port: *port, Security: *security, Username: *username, Password: string(password), From: *from}
	if fromName != nil {
		c.FromName = *fromName
	}
	return &c, nil
}

// password is the one to use with in: the given one, or the stored one
// when it belongs to the same login on the same server.
func (in *MailInput) password(old *mailer.Config) (string, error) {
	switch {
	case in.Password != nil:
		return *in.Password, nil
	case old == nil:
		return "", missing("password", "password: missing field")
	case old.Host != in.Host || old.Username != in.Username:
		return "", missing("password", "password: give it again when the server or the user name changes")
	}
	return old.Password, nil
}

func shown(c *mailer.Config) *Mail {
	return &Mail{Host: c.Host, Port: c.Port, Security: c.Security, Username: c.Username, PasswordSet: true, From: c.From, FromName: c.FromName}
}

// Mail returns the account; nil when none is configured.
func (s *Settings) Mail(ctx context.Context) (*Mail, error) {
	c, err := s.stored(ctx, s.DB.Pool, "")
	if err != nil || c == nil {
		return nil, err
	}
	return shown(c), nil
}

// SaveMail stores the account.
func (s *Settings) SaveMail(ctx context.Context, in MailInput) (*Mail, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		old, err := s.stored(ctx, tx, " FOR UPDATE")
		if err != nil && in.Password == nil {
			return err
		}
		password, err := in.password(old)
		if err != nil {
			return err
		}
		ct, nonce, keyID, err := secrets.SealField(s.Vault, table, rowName, smtpPassword, []byte(password))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE portal_settings SET smtp_host = $1, smtp_port = $2, smtp_security = $3, smtp_username = $4, smtp_from = $5,
			smtp_from_name = $6, smtp_password_ct = $7, smtp_password_nonce = $8, smtp_key_id = $9, version = version + 1, updated_at = $10`,
			in.Host, in.Port, in.Security, in.Username, in.From, in.FromName, ct, nonce, keyID, time.Now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Mail(ctx)
}

// DeleteMail turns mail off; it reports whether there was an account.
func (s *Settings) DeleteMail(ctx context.Context) (bool, error) {
	tag, err := s.DB.Pool.Exec(ctx, `UPDATE portal_settings SET smtp_host = NULL, smtp_port = NULL, smtp_security = NULL, smtp_username = NULL,
		smtp_from = NULL, smtp_from_name = NULL, smtp_password_ct = NULL, smtp_password_nonce = NULL, smtp_key_id = NULL, version = version + 1,
		updated_at = $1 WHERE smtp_host IS NOT NULL`, time.Now())
	return tag.RowsAffected() > 0, err
}

// TestMail sends one mail with the given account and stores nothing. A
// failure on the server's side is a result, not an error.
func (s *Settings) TestMail(ctx context.Context, t MailTest) (MailResult, error) {
	in := MailInput{Host: t.Host, Port: t.Port, Security: t.Security, Username: t.Username, Password: t.Password, From: t.From, FromName: t.FromName}
	if err := in.normalize(); err != nil {
		return MailResult{}, err
	}
	to, ok := mailer.ParseAddress(t.To)
	if !ok {
		return MailResult{}, invalid("to", "to must be one plain address")
	}
	var old *mailer.Config
	if in.Password == nil {
		var err error
		if old, err = s.stored(ctx, s.DB.Pool, ""); err != nil {
			return MailResult{}, err
		}
	}
	password, err := in.password(old)
	if err != nil {
		return MailResult{}, err
	}
	err = s.Sender.Send(ctx, in.config(password), mailer.Mail{To: to, Subject: "claudam 测试邮件",
		Text: "这是管理员在系统页点「测试」发出的邮件。收到它，说明这组发信设置能用。\n"})
	var failed *mailer.Error
	if errors.As(err, &failed) {
		return MailResult{Result: failed.Class, Code: failed.Code}, nil
	}
	if err != nil {
		return MailResult{}, err
	}
	return MailResult{Result: resultOK}, nil
}

// Send sends a mail with the stored account, or returns
// mailer.ErrNotConfigured.
func (s *Settings) Send(ctx context.Context, m mailer.Mail) error {
	c, err := s.stored(ctx, s.DB.Pool, "")
	if err != nil {
		return err
	}
	if c == nil {
		return mailer.ErrNotConfigured
	}
	return s.Sender.Send(ctx, *c, m)
}

// Registration is whether new accounts can be made (03 §4.13).
type Registration struct {
	Open         bool `json:"open"`
	PilotEnabled bool `json:"pilotEnabled"`
}

func (s *Settings) Registration(ctx context.Context) (Registration, error) {
	st, err := s.DB.PortalState(ctx)
	return Registration{Open: st.RegistrationOpen && !s.PilotConfigured, PilotEnabled: s.PilotEnabled}, err
}

// SetRegistration opens or pauses registration. While a trial is
// configured, usable or not, it stays closed to everybody else.
func (s *Settings) SetRegistration(ctx context.Context, open bool) (Registration, error) {
	if open && s.PilotConfigured {
		return Registration{}, resources.Errf(resources.CodeConflict, "a restricted trial is configured (CLAUDAM_USER_PILOT_EMAILS_FILE); remove it before opening registration").
			WithDetail("reason", "NotAvailable")
	}
	if _, err := s.DB.Pool.Exec(ctx, `UPDATE portal_settings SET registration_open = $1, version = version + 1, updated_at = $2
		WHERE registration_open <> $1`, open, time.Now()); err != nil {
		return Registration{}, err
	}
	return s.Registration(ctx)
}
