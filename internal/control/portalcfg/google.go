package portalcfg

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/googleid"
	"claudam/internal/control/secrets"
)

const googleSecret = "google_client_secret"

var (
	clientIDRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}$`)
	clientSecretRe = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
)

// GoogleInput is a PUT of the Google client. An absent secret keeps the
// stored one while the client stays the same.
type GoogleInput struct {
	ClientID     string  `json:"clientId"`
	ClientSecret *string `json:"clientSecret" claudam:"optional"`
}

// GoogleLogin is the Google client as shown to the operator.
type GoogleLogin struct {
	ClientID  *string `json:"clientId"`
	SecretSet bool    `json:"secretSet"`
	// RedirectURI is the callback address to register with Google; nil
	// while the portal has no address.
	RedirectURI *string `json:"redirectUri"`
}

func (s *Settings) storedGoogle(ctx context.Context, q querier, lock string) (id, secret string, err error) {
	var clientID, keyID *string
	var ct, nonce []byte
	if err := q.QueryRow(ctx, `SELECT google_client_id, google_secret_ct, google_secret_nonce, google_key_id FROM portal_settings`+lock).
		Scan(&clientID, &ct, &nonce, &keyID); err != nil {
		return "", "", err
	}
	if clientID == nil || keyID == nil {
		return "", "", nil
	}
	b, err := secrets.OpenField(s.Vault, table, rowName, googleSecret, ct, nonce, *keyID)
	if err != nil {
		return "", "", fmt.Errorf("opening the stored Google client secret: %w", err)
	}
	return *clientID, string(b), nil
}

// GoogleLogin returns the client without its secret.
func (s *Settings) GoogleLogin(ctx context.Context) (GoogleLogin, error) {
	var g GoogleLogin
	if s.RedirectURI != "" {
		g.RedirectURI = &s.RedirectURI
	}
	err := s.DB.Pool.QueryRow(ctx, `SELECT google_client_id FROM portal_settings`).Scan(&g.ClientID)
	g.SecretSet = g.ClientID != nil
	return g, err
}

// SaveGoogle stores the client.
func (s *Settings) SaveGoogle(ctx context.Context, in GoogleInput) (GoogleLogin, error) {
	if !clientIDRe.MatchString(in.ClientID) {
		return GoogleLogin{}, invalid("clientId", "clientId must be the client ID from the Google project")
	}
	if in.ClientSecret != nil && !clientSecretRe.MatchString(*in.ClientSecret) {
		return GoogleLogin{}, invalid("clientSecret", "clientSecret must be 1 to 256 printable characters without spaces")
	}
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		oldID, secret, err := s.storedGoogle(ctx, tx, " FOR UPDATE")
		switch {
		case in.ClientSecret != nil:
			secret = *in.ClientSecret
		case err != nil:
			return err
		case oldID != in.ClientID:
			return missing("clientSecret", "clientSecret: missing field; a client needs its own secret")
		}
		ct, nonce, keyID, err := secrets.SealField(s.Vault, table, rowName, googleSecret, []byte(secret))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE portal_settings SET google_client_id = $1, google_secret_ct = $2, google_secret_nonce = $3, google_key_id = $4,
			version = version + 1, updated_at = $5`, in.ClientID, ct, nonce, keyID, time.Now())
		return err
	})
	if err != nil {
		return GoogleLogin{}, err
	}
	return s.GoogleLogin(ctx)
}

// DeleteGoogle turns Google sign-in off; it reports whether it was on.
// Linked accounts stay linked.
func (s *Settings) DeleteGoogle(ctx context.Context) (bool, error) {
	tag, err := s.DB.Pool.Exec(ctx, `UPDATE portal_settings SET google_client_id = NULL, google_secret_ct = NULL, google_secret_nonce = NULL,
		google_key_id = NULL, version = version + 1, updated_at = $1 WHERE google_client_id IS NOT NULL`, time.Now())
	return tag.RowsAffected() > 0, err
}

// GoogleClient signs users in with the stored client; the secret does not
// leave this package.
type GoogleClient struct{ Settings *Settings }

// ClientID is the stored client; empty when Google sign-in is off.
func (g GoogleClient) ClientID(ctx context.Context) (string, error) {
	l, err := g.Settings.GoogleLogin(ctx)
	if err != nil || l.ClientID == nil {
		return "", err
	}
	return *l.ClientID, nil
}

// URL is where the browser goes to sign in.
func (g GoogleClient) URL(r googleid.Request) string { return g.Settings.Google.URL(r) }

// Exchange trades an authorization code for an ID token. It wants the
// client the login started with.
func (g GoogleClient) Exchange(ctx context.Context, grant googleid.Grant) (string, error) {
	id, secret, err := g.Settings.storedGoogle(ctx, g.Settings.DB.Pool, "")
	if err != nil {
		return "", err
	}
	if id == "" || id != grant.ClientID {
		return "", googleid.ErrNotConfigured
	}
	return g.Settings.Google.Exchange(ctx, grant, secret)
}
