package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

// Work VM monitoring (03 §4.6, 08 rule 5.26): forwarded to the agent of
// the tenant's host, which reads PVE's RRD; nothing is stored here.

func init() { extraRoutes = append(extraRoutes, (*Server).routesMetrics) }

func (s *Server) routesMetrics() {
	s.handle("GET /api/v1/tenants/{id}/metrics/work", s.tenantWorkMetrics)
}

// metricsRanges are the ranges the agent takes (03 §2.1).
var metricsRanges = map[string]bool{"30m": true, "1h": true, "24h": true, "3d": true, "7d": true}

// metricsTimeout covers the agent's two PVE reads of up to 10 s each.
const metricsTimeout = 25 * time.Second

// workMetricsAgent is what the handler needs from a connection to an agent.
type workMetricsAgent interface {
	WorkMetrics(ctx context.Context, name, rng string) (json.RawMessage, error)
	Close()
}

// metricsAgent returns a client for a connected host; tests replace it
// through metricsAgentHook.
func (s *Server) metricsAgent(ctx context.Context, host string) (workMetricsAgent, error) {
	if s.metricsAgentHook != nil {
		return s.metricsAgentHook(ctx, host)
	}
	if s.Sync == nil || !s.Sync.Connected(host) {
		return nil, errHostDisconnected
	}
	c, err := s.Sync.Client(ctx, host)
	if err != nil {
		return nil, err
	}
	return c, nil
}

var errHostDisconnected = errors.New("host not connected")

func hostDisconnected(host string) error {
	return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "host %s is not connected", host).
		WithDetail("reason", "HostDisconnected")
}

func (s *Server) tenantWorkMetrics(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "1h"
	}
	if !metricsRanges[rng] {
		return Errorf(http.StatusBadRequest, resources.CodeSchemaInvalidValue, "range must be one of 30m, 1h, 24h, 3d, 7d").
			WithDetail("field", "range")
	}
	t, err := tenants.Get(ctx, s.DB.Pool, r.PathValue("id"))
	if err != nil {
		return err
	}
	if t.Host == nil || t.Phase == tenants.Purged {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "tenant %s has no work VM", t.ID).WithDetail("reason", "NoWorkVM")
	}
	host := *t.Host
	c, err := s.metricsAgent(ctx, host)
	if err != nil {
		return hostDisconnected(host)
	}
	defer c.Close()
	actx, cancel := context.WithTimeout(ctx, metricsTimeout)
	defer cancel()
	raw, err := c.WorkMetrics(actx, t.ID, rng)
	if err == nil {
		out, ferr := sinceCreated(raw, t.CreatedAt)
		if ferr != nil {
			s.Log.Warn("work metrics", "tenant", t.ID, "host", host, "err", ferr)
			return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "the agent on %s could not read the history", host).
				WithDetail("reason", "MetricsUnavailable")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
		return nil
	}
	var ae *agentclient.Error
	switch {
	case agentclient.IsUnknownRoute(err):
		return Errorf(http.StatusConflict, resources.CodeConflict, "the agent on %s does not serve metrics yet; upgrade it", host).
			WithDetail("reason", "AgentTooOld")
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		e := Errorf(http.StatusNotFound, resources.CodeNotFound, "tenant %s has no work VM", t.ID)
		if reason, _ := ae.Details["reason"].(string); reason != "" {
			e = e.WithDetail("reason", reason)
		}
		return e
	case errors.As(err, &ae):
		// The agent answered (PVE failed, the agent is starting): the
		// message stays in the log, the answer carries only the code.
		s.Log.Warn("work metrics", "tenant", t.ID, "host", host, "err", err)
		return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "the agent on %s could not read the history", host).
			WithDetail("reason", "MetricsUnavailable")
	}
	s.Log.Warn("work metrics", "tenant", t.ID, "host", host, "err", err)
	return hostDisconnected(host)
}

// sinceCreated drops the buckets that start before the tenant was created
// and adds "since" (03 §4.6, 08 rule 5.26): PVE keeps a deleted VM's RRD,
// so a reused slot would show the previous VM's history (07 §2.43). The
// bucket that straddles the creation goes too. Everything else in the
// agent's answer stays as it was, field for field.
func sinceCreated(raw json.RawMessage, created time.Time) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	var pts []json.RawMessage
	if err := json.Unmarshal(m["points"], &pts); err != nil {
		return nil, err
	}
	from := created.Unix()
	kept := make([]json.RawMessage, 0, len(pts))
	for _, p := range pts {
		var b struct {
			T *int64 `json:"t"`
		}
		if err := json.Unmarshal(p, &b); err != nil || b.T == nil {
			return nil, errors.New("a point without t")
		}
		if *b.T >= from {
			kept = append(kept, p)
		}
	}
	var err error
	if m["points"], err = json.Marshal(kept); err != nil {
		return nil, err
	}
	if m["since"], err = json.Marshal(created.UTC().Format(time.RFC3339)); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}
