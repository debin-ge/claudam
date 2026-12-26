package portal

import (
	"errors"
	"net/http"
	"time"

	"claudam/internal/resources"
)

// The Meridian in an environment: where it is reached, the keys for it and
// the subscriptions it is logged in to (docs/13, 03 §4.12).

// Meridian is the entrance to an environment's Meridian.
type Meridian struct {
	// State is NotSet, Preparing, Ready or Closed. Why it is closed is not
	// said.
	State string `json:"state"`
	// BaseURL is nil unless Preparing or Ready.
	BaseURL *string `json:"baseUrl"`
	MaxKeys int     `json:"maxKeys"`
}

// APIKey is a key for the entrance, without its value.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Suffix     string     `json:"suffix"`
	CreatedAt  time.Time  `json:"createdAt"`
	RotatedAt  *time.Time `json:"rotatedAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

// Subscriptions is what a Meridian says it is logged in to.
type Subscriptions struct {
	ObservedAt time.Time      `json:"observedAt"`
	Items      []Subscription `json:"items"`
}

// Subscription is one of them. Plan and Account are nil while unknown.
type Subscription struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Current   bool         `json:"current"`
	Plan      *string      `json:"plan"`
	Account   *string      `json:"account"`
	Connected bool         `json:"connected"`
	FiveHour  *QuotaWindow `json:"fiveHour"`
	SevenDay  *QuotaWindow `json:"sevenDay"`
}

// QuotaWindow is how much of a limit is used, 0 to 1; nil is unknown, not
// zero.
type QuotaWindow struct {
	Utilization *float64   `json:"utilization"`
	ResetsAt    *time.Time `json:"resetsAt"`
}

func (s *Server) routesMeridian() {
	s.handle(route{pattern: "GET /environments/{id}/meridian", run: s.getMeridian, env: true})
	s.handle(route{pattern: "GET /environments/{id}/subscriptions", run: s.getSubscriptions, env: true})
	s.handle(route{pattern: "GET /environments/{id}/api-keys", run: s.listAPIKeys, env: true})
	s.handle(route{pattern: "POST /environments/{id}/api-keys", run: s.createAPIKey, env: true, verify: true})
	s.handle(route{pattern: "POST /environments/{id}/api-keys/{key}/rotate", run: s.rotateAPIKey, env: true, verify: true})
	s.handle(route{pattern: "POST /environments/{id}/api-keys/{key}/reveal", run: s.revealAPIKey, env: true, verify: true})
	s.handle(route{pattern: "DELETE /environments/{id}/api-keys/{key}", run: s.deleteAPIKey, env: true, verify: true})
}

func (s *Server) getMeridian(c *call) error {
	m, err := s.Environments.Meridian(c.ctx(), c.user.ID, c.env)
	if err != nil {
		return err
	}
	return c.ok(m)
}

func (s *Server) getSubscriptions(c *call) error {
	v, err := s.Environments.Subscriptions(c.ctx(), c.user.ID, c.env)
	if errors.Is(err, ErrMeridianUnavailable) {
		return refuse(http.StatusServiceUnavailable, resources.CodeUnavailable, "MeridianUnavailable", "the Meridian in this environment did not answer")
	}
	if err != nil {
		return err
	}
	if v.Items == nil {
		v.Items = []Subscription{}
	}
	return c.ok(v)
}

func (s *Server) listAPIKeys(c *call) error {
	list, err := s.Environments.APIKeys(c.ctx(), c.user.ID, c.env)
	if err != nil {
		return err
	}
	if list == nil {
		list = []APIKey{}
	}
	return c.ok(map[string]any{"items": list})
}

// apiKeyChange is this request as a change to an API key. The record has the
// key's id, never its name or value.
func (c *call) apiKeyChange(status int) KeyChange { return c.changeOf("key", status) }

// apiKey answers with a key and its value.
func (c *call) apiKey(status int, k APIKey, value string, err error) error {
	if err := c.keyChanged(err); err != nil {
		return err
	}
	return c.json(status, map[string]any{"key": k, "value": value})
}

type apiKeyReq struct {
	Name string `json:"name"`
}

func (s *Server) createAPIKey(c *call) error {
	c.result("invalid")
	var req apiKeyReq
	if err := c.decode(&req); err != nil {
		return err
	}
	c.result("ok")
	k, value, err := s.Environments.CreateAPIKey(c.ctx(), c.env, c.apiKeyChange(http.StatusCreated), req.Name)
	return c.apiKey(http.StatusCreated, k, value, err)
}

func (s *Server) rotateAPIKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	k, value, err := s.Environments.RotateAPIKey(c.ctx(), c.env, c.apiKeyChange(http.StatusOK), c.r.PathValue("key"))
	return c.apiKey(http.StatusOK, k, value, err)
}

// revealAPIKey is a POST for the reason revealPrivateKey is one.
func (s *Server) revealAPIKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	k, value, err := s.Environments.RevealAPIKey(c.ctx(), c.env, c.apiKeyChange(http.StatusOK), c.r.PathValue("key"))
	return c.apiKey(http.StatusOK, k, value, err)
}

func (s *Server) deleteAPIKey(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.result("ok")
	if err := c.keyChanged(s.Environments.DeleteAPIKey(c.ctx(), c.env, c.apiKeyChange(http.StatusNoContent), c.r.PathValue("key"))); err != nil {
		return err
	}
	return c.empty(http.StatusNoContent)
}
