package portal

import (
	"context"
	"errors"
	"net/http"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Environments is everything the portal can see of and do to tenants (12
// §2.2, §7). internal/control/portalenv implements it; every method looks
// at the owner itself, whatever was checked before.
type Environments interface {
	// Environments lists the user's, the oldest first.
	Environments(ctx context.Context, userID string) ([]Environment, error)
	// Environment is one of the user's, or pg.ErrNotFound.
	Environment(ctx context.Context, userID, id string) (Environment, error)

	// The operations on login keys (08 rule 5.18). They return
	// pg.ErrNotFound for what is not the user's, pg.ErrUserDisabled,
	// pg.ErrSessionEnded, ErrNotAvailable when it cannot be done now, and
	// for a public key that is not one a *resources.Error about publicKey.
	SetLoginKey(ctx context.Context, id string, by KeyChange, publicKey string) error
	GenerateLoginKey(ctx context.Context, id string, by KeyChange) error
	RevokeLoginKey(ctx context.Context, id string, by KeyChange) error
	ForgetPrivateKey(ctx context.Context, id string, by KeyChange) error
	// PrivateKey is ErrNoStoredKey when none is stored. The caller clears
	// the key.
	PrivateKey(ctx context.Context, id string, by KeyChange) (LoginKey, error)

	// Meridian is how the environment's Meridian is reached (13).
	Meridian(ctx context.Context, userID, id string) (Meridian, error)
	// Subscriptions asks that Meridian what it is logged in to, or returns
	// ErrMeridianUnavailable.
	Subscriptions(ctx context.Context, userID, id string) (Subscriptions, error)
	// APIKeys lists the keys for it, the newest first.
	APIKeys(ctx context.Context, userID, id string) ([]APIKey, error)

	// The operations on these keys (13 §4), with the errors above and
	// pg.ErrNotFound for a key that is not the environment's. Making one is
	// ErrKeyLimit when there are too many, and a *resources.Error about name
	// for a name that is not one.
	CreateAPIKey(ctx context.Context, id string, by KeyChange, name string) (APIKey, string, error)
	RotateAPIKey(ctx context.Context, id string, by KeyChange, keyID string) (APIKey, string, error)
	RevealAPIKey(ctx context.Context, id string, by KeyChange, keyID string) (APIKey, string, error)
	DeleteAPIKey(ctx context.Context, id string, by KeyChange, keyID string) error
}

// Refusals of Environments.
var (
	ErrNotAvailable = errors.New("not possible in this state")
	ErrNoStoredKey  = errors.New("no private key is stored")

	ErrKeyLimit            = errors.New("as many keys as there can be")
	ErrMeridianUnavailable = errors.New("the Meridian cannot be read")
)

// KeyChange is who changes a key, and the record of it, which is written in
// the same transaction. The record names the key: a login key by its
// fingerprint, an API key by its id.
type KeyChange struct {
	Revoke          bool
	UserID, Session string
	Audit           func(key string) pg.Audit
}

// LoginKey is a login private key as the platform generated it.
type LoginKey struct {
	Fingerprint string
	PEM         []byte
}

// Environment is a tenant as its owner sees it (03 §4.12). Fields are listed
// one by one: nothing here may name the host, the proxy, a reason or the
// operator's note (12 §2.2).
type Environment struct {
	Term  *pg.Term `json:"term,omitempty"`
	ID    string   `json:"id"`
	State string   `json:"state"`
	// Power, EgressIP, Resources and DeliveredAt are nil while unknown.
	Power              *string               `json:"power"`
	EgressIP           *string               `json:"egressIP"`
	Resources          *EnvironmentResources `json:"resources"`
	Software           []string              `json:"software"`
	DeliveredAt        *time.Time            `json:"deliveredAt"`
	DeleteAfter        *time.Time            `json:"deleteAfter,omitempty"`
	CanManage          bool                  `json:"canManage"`
	Access             EnvironmentAccess     `json:"access"`
	Services           []EnvironmentService  `json:"services"`
	CanOpenPorts       bool                  `json:"canOpenPorts"`
	PlainHTTPAvailable bool                  `json:"plainHttpAvailable"`
}

// EnvironmentResources is the size of the work VM.
type EnvironmentResources struct {
	Cores     int   `json:"cores"`
	MemoryMiB int64 `json:"memoryMiB"`
	DiskGiB   int64 `json:"diskGiB"`
}

// EnvironmentAccess is how to log in.
type EnvironmentAccess struct {
	State string `json:"state"`
	// Login and KnownHosts are nil while there is nowhere to connect to.
	Login            *string `json:"login"`
	KnownHosts       *string `json:"knownHosts"`
	KeyFingerprint   *string `json:"keyFingerprint"`
	KeySource        *string `json:"keySource"`
	PrivateKeyStored bool    `json:"privateKeyStored"`
}

// EnvironmentService is an open port.
type EnvironmentService struct {
	Port      int     `json:"port"`
	Protocol  string  `json:"protocol"`
	PlainHTTP bool    `json:"plainHttp"`
	Note      string  `json:"note"`
	URL       *string `json:"url"`
	Live      bool    `json:"live"`
	Meridian  bool    `json:"meridian,omitempty"`
}

func (s *Server) routesEnvironments() {
	s.handle(route{pattern: "GET /environments", run: s.listEnvironments})
	s.handle(route{pattern: "GET /environments/{id}", run: s.getEnvironment, env: true})
	s.handle(route{pattern: "PUT /environments/{id}/access-key", run: s.putLoginKey, env: true, verify: true})
	s.handle(route{pattern: "DELETE /environments/{id}/access-key", run: s.deleteLoginKey, env: true, verify: true})
	s.handle(route{pattern: "POST /environments/{id}/actions/generate-access-key", run: s.generateLoginKey, env: true, verify: true})
	s.handle(route{pattern: "POST /environments/{id}/credentials/access-key/reveal", run: s.revealPrivateKey, env: true, verify: true})
	s.handle(route{pattern: "DELETE /environments/{id}/credentials/access-key", run: s.forgetPrivateKey, env: true, verify: true})
	s.routesMeridian()
	// Not open to users for now (08 rule 1.20): refused before anything
	// else is asked of them.
	for _, p := range []string{"POST /environments/{id}/actions/start", "POST /environments/{id}/actions/stop",
		"POST /environments/{id}/actions/reset", "PUT /environments/{id}/services"} {
		s.handle(route{pattern: p, run: notOpen, env: true, closed: true, verify: true})
	}
}

// notOpen is never reached while its route is closed.
func notOpen(c *call) error { return c.empty(http.StatusNotImplemented) }

func (s *Server) listEnvironments(c *call) error {
	list, err := s.Environments.Environments(c.ctx(), c.user.ID)
	if err != nil {
		return err
	}
	if list == nil {
		list = []Environment{}
	}
	return c.ok(map[string]any{"items": list})
}

func (s *Server) getEnvironment(c *call) error {
	e, err := s.Environments.Environment(c.ctx(), c.user.ID, c.env)
	if err != nil {
		return err
	}
	return c.ok(e)
}

// keyChange is this request as a change to a login key. What the record says
// of the key is its fingerprint.
func (c *call) keyChange(status int) KeyChange { return c.changeOf("fingerprint", status) }

// changeOf is this request as a change to a key; the record has what it is
// called under name.
func (c *call) changeOf(name string, status int) KeyChange {
	return KeyChange{Revoke: c.r.Method == http.MethodDelete, UserID: c.user.ID, Session: c.session.ID, Audit: func(key string) pg.Audit {
		if key != "" {
			c.summary[name] = key
		}
		return c.auditRecord(status)
	}}
}

// keyChanged finishes one: the record is there exactly when the change is.
func (c *call) keyChanged(err error) error {
	switch {
	case err == nil:
		c.audited = true
		return nil
	case errors.Is(err, ErrNotAvailable):
		err = conflict("NotAvailable", "this is not possible right now")
	case errors.Is(err, ErrNoStoredKey):
		err = refuse(http.StatusNotFound, resources.CodeNotFound, "NoStoredKey", "no private key is stored")
	case errors.Is(err, ErrKeyLimit):
		err = conflict("KeyLimitReached", "there are as many keys as there can be; delete one first")
	default:
		err = userChangeRefused(err)
	}
	delete(c.summary, "fingerprint")
	delete(c.summary, "key")
	c.result("refused")
	return err
}

// access answers with the login data as they are now.
func (s *Server) access(c *call) error {
	e, err := s.Environments.Environment(c.ctx(), c.user.ID, c.env)
	if err != nil {
		return err
	}
	return c.ok(map[string]any{"access": e.Access})
}

type loginKeyReq struct {
	PublicKey string `json:"publicKey"`
}

func (s *Server) putLoginKey(c *call) error {
	c.result("invalid")
	var req loginKeyReq
	if err := c.decode(&req); err != nil {
		return err
	}
	c.result("ok")
	if err := c.keyChanged(s.Environments.SetLoginKey(c.ctx(), c.env, c.keyChange(http.StatusOK), req.PublicKey)); err != nil {
		return err
	}
	return s.access(c)
}

func (s *Server) generateLoginKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	if err := c.keyChanged(s.Environments.GenerateLoginKey(c.ctx(), c.env, c.keyChange(http.StatusOK))); err != nil {
		return err
	}
	return s.access(c)
}

func (s *Server) deleteLoginKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	if err := c.keyChanged(s.Environments.RevokeLoginKey(c.ctx(), c.env, c.keyChange(http.StatusNoContent))); err != nil {
		return err
	}
	return c.empty(http.StatusNoContent)
}

func (s *Server) forgetPrivateKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	if err := c.keyChanged(s.Environments.ForgetPrivateKey(c.ctx(), c.env, c.keyChange(http.StatusNoContent))); err != nil {
		return err
	}
	return c.empty(http.StatusNoContent)
}

// revealPrivateKey is a POST so that the Origin check covers it: a page on
// another subdomain could make the browser send a GET (03 §4.12).
func (s *Server) revealPrivateKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	k, err := s.Environments.PrivateKey(c.ctx(), c.env, c.keyChange(http.StatusOK))
	defer clear(k.PEM)
	if err := c.keyChanged(err); err != nil {
		return err
	}
	return c.ok(map[string]any{"fingerprint": k.Fingerprint, "privateKey": string(k.PEM)})
}
