// Package agentclient is the control plane's client of the agent API
// (03 §1–§2): mutual TLS with the agent's key pinned, the Claudam-Controller
// header on every request, and errors decoded into *Error.
package agentclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"claudam/internal/pki"
	"claudam/internal/resources"
)

// Error is a non-2xx answer from the agent.
type Error struct {
	Status     int
	Code       string
	Message    string
	Details    map[string]any
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	return fmt.Sprintf("agent answered %d %s: %s", e.Status, e.Code, e.Message)
}

// IsCode reports whether err is an agent error with the given code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// IsClientError reports a 4xx answer (not retried, 03 §3.2).
func IsClientError(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status >= 400 && e.Status < 500
}

// Identity is what the client presents.
type Identity struct {
	ControllerID string
	Epoch        func() int64
	Client       pki.KeyPair
	AgentCA      []byte
	// Refused, when set, is called whenever the agent refuses this
	// controller (StaleController or UnknownController), with the
	// request path (01 §7.1: the refused controller turns read-only).
	Refused func(path string, e *Error)
}

// TakeoverPath is the agent's takeover endpoint.
const TakeoverPath = "/v1/controller/takeover"

// Client talks to one agent.
type Client struct {
	Base string // https://host:9443
	ID   Identity
	Pin  string // expected agent SPKI pin
	// AltPin is also accepted while an agent certificate renewal is in
	// flight (03 §3.6).
	AltPin string
	Proxy  string // optional socks5:// or http:// proxy (CLAUDAM_AGENT_PROXY)
	// Timeout overrides RequestTimeout (tests); a long-poll adds its wait.
	Timeout time.Duration
	hc      *http.Client
	tr      *http.Transport
	peer    atomic.Pointer[x509.Certificate]
	// current: the agent lists resources.APIVersion in /v1/info. Until
	// Info has said so the client sends the legacy envelope version and
	// release schema, which every agent accepts (08 rule 3.5).
	current atomic.Bool
}

// apiVersion is the envelope version this agent is sent.
func (c *Client) apiVersion() string {
	if c.current.Load() {
		return resources.APIVersion
	}
	return resources.LegacyAPIVersion
}

// ReleaseSchema is the AgentRelease schema this agent is sent.
func (c *Client) ReleaseSchema() string {
	if c.current.Load() {
		return resources.AgentReleaseSchema
	}
	return resources.LegacyAgentReleaseSchema
}

// New builds a client.
func New(base, pin string, id Identity, proxy string) (*Client, error) {
	return NewPinned(base, pin, "", id, proxy)
}

// NewPinned builds a client that accepts either of two agent pins.
func NewPinned(base, pin, altPin string, id Identity, proxy string) (*Client, error) {
	c := &Client{Base: strings.TrimRight(base, "/"), ID: id, Pin: pin, AltPin: altPin, Proxy: proxy}
	tr, err := c.transport()
	if err != nil {
		return nil, err
	}
	c.tr = tr
	c.hc = &http.Client{Transport: tr}
	return c, nil
}

func (c *Client) transport() (*http.Transport, error) {
	cfg, err := pki.ClientConfig(c.ID.Client, c.ID.AgentCA, c.Pin, c.AltPin)
	if err != nil {
		return nil, err
	}
	verify := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := verify(cs); err != nil {
			return err
		}
		c.peer.Store(cs.PeerCertificates[0])
		return nil
	}
	tr := &http.Transport{
		TLSClientConfig:     cfg,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	if c.Proxy != "" {
		u, err := url.Parse(c.Proxy)
		if err != nil {
			return nil, fmt.Errorf("agent proxy: %w", err)
		}
		tr.Proxy = http.ProxyURL(u)
	}
	return tr, nil
}

// Fresh returns a client that shares nothing with c's connection pool (the
// firewall transaction check must use new connections, 03 §3.3).
func (c *Client) Fresh() (*Client, error) {
	f, err := NewPinned(c.Base, c.Pin, c.AltPin, c.ID, c.Proxy)
	if f != nil {
		f.Timeout = c.Timeout
	}
	return f, err
}

// PeerCertificate is the agent certificate of the last connection this
// client opened, or nil.
func (c *Client) PeerCertificate() *x509.Certificate { return c.peer.Load() }

// Close drops idle connections.
func (c *Client) Close() { c.tr.CloseIdleConnections() }

// Do sends a request and decodes a JSON answer into out (if non-nil).
// It returns the HTTP status for 2xx answers.
func (c *Client) Do(ctx context.Context, method, path string, hdr http.Header, body io.Reader, ctype string, out any) (int, error) {
	return c.do(ctx, c.timeout(RequestTimeout), method, path, hdr, body, ctype, out)
}

// RequestTimeout is the hard limit of one request to the agent; a status
// long-poll gets its wait on top (03 §3.1).
const RequestTimeout = 30 * time.Second

// UploadTimeout is the limit of an artifact upload.
const UploadTimeout = 10 * time.Minute

func (c *Client) timeout(d time.Duration) time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return d
}

func (c *Client) do(ctx context.Context, limit time.Duration, method, path string, hdr http.Header, body io.Reader, ctype string, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return 0, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", ctype)
	}
	// Both header names: agents of schema revision 3 and below read only
	// the legacy ones (08 rule 3.5).
	resources.SetHeader(req.Header, resources.HeaderController, c.ID.ControllerID+";epoch="+strconv.FormatInt(c.ID.Epoch(), 10))
	rid := make([]byte, 8)
	_, _ = rand.Read(rid)
	resources.SetHeader(req.Header, resources.HeaderRequestID, hex.EncodeToString(rid))
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode}
		var env struct {
			Error *resources.Error `json:"error"`
		}
		if json.Unmarshal(b, &env) == nil && env.Error != nil {
			e.Code, e.Message, e.Details = env.Error.Code, env.Error.Message, env.Error.Details
		}
		if ra, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			e.RetryAfter = time.Duration(ra) * time.Second
		}
		if c.ID.Refused != nil && (e.Code == resources.CodeStaleController || e.Code == resources.CodeUnknownController) {
			c.ID.Refused(path, e)
		}
		return resp.StatusCode, e
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decoding %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	_, err := c.Do(ctx, http.MethodGet, path, nil, nil, "", out)
	return err
}

func (c *Client) sendJSON(ctx context.Context, method, path string, in, out any) (int, error) {
	var b []byte
	switch v := in.(type) {
	case []byte:
		b = v
	case json.RawMessage:
		b = v
	default:
		var err error
		if b, err = json.Marshal(in); err != nil {
			return 0, err
		}
	}
	return c.Do(ctx, method, path, nil, bytes.NewReader(b), "application/json; charset=utf-8", out)
}

// ParseStore splits a Claudam-Store (or CC-Store) header.
func ParseStore(h string) (storeID string, seq int64) {
	id, rest, _ := strings.Cut(h, ";")
	if v, ok := strings.CutPrefix(strings.TrimSpace(rest), "seq="); ok {
		seq, _ = strconv.ParseInt(v, 10, 64)
	}
	return strings.TrimSpace(id), seq
}

// ---------- typed calls ----------

// Info is GET /v1/info.
type Info struct {
	Version        string           `json:"version"`
	SchemaRevision int              `json:"schemaRevision"`
	APIVersions    []string         `json:"apiVersions"`
	StoreID        string           `json:"storeId"`
	StatusSeq      int64            `json:"statusSeq"`
	EventSeq       int64            `json:"eventSeq"`
	BootID         string           `json:"bootId"`
	StartedAt      string           `json:"startedAt"`
	State          string           `json:"state"`
	Node           string           `json:"node"`
	HostNumber     int              `json:"hostNumber"`
	Counts         map[string]int64 `json:"counts"`
	// Layout is the agent's layout, "claudam-agent" or the legacy
	// "cc-agent"; empty from agents built before it was reported
	// (03 §2.1).
	Layout string `json:"layout"`
}

// Info fetches agent information.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var v Info
	err := c.getJSON(ctx, "/v1/info", &v)
	if err == nil {
		c.current.Store(slices.Contains(v.APIVersions, resources.APIVersion))
	}
	return v, err
}

// Manifest is GET /v1/manifest.
type Manifest struct {
	StoreID   string `json:"storeId"`
	StatusSeq int64  `json:"statusSeq"`
	Resources []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Generation int64  `json:"generation"`
		SpecDigest string `json:"specDigest"`
		Phase      string `json:"phase"`
	} `json:"resources"`
	Tombstones []struct {
		Kind           string `json:"kind"`
		Name           string `json:"name"`
		LastGeneration int64  `json:"lastGeneration"`
	} `json:"tombstones"`
	Secrets []struct {
		Name       string `json:"name"`
		Version    int64  `json:"version"`
		Type       string `json:"type"`
		Referenced bool   `json:"referenced"`
	} `json:"secrets"`
}

// Manifest fetches the agent's manifest.
func (c *Client) Manifest(ctx context.Context) (Manifest, error) {
	var v Manifest
	return v, c.getJSON(ctx, "/v1/manifest", &v)
}

// StatusItem is one entry of a status change batch.
type StatusItem struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Generation int64           `json:"generation"`
	StatusSeq  int64           `json:"statusSeq"`
	Status     json.RawMessage `json:"status"`
}

// StatusChanges is GET /v1/status/changes.
type StatusChanges struct {
	StoreID string       `json:"storeId"`
	Seq     int64        `json:"seq"`
	Items   []StatusItem `json:"items"`
}

// StatusChanges long-polls status changes.
func (c *Client) StatusChanges(ctx context.Context, store string, since int64, wait time.Duration) (StatusChanges, error) {
	var v StatusChanges
	q := url.Values{"store": {store}, "since": {strconv.FormatInt(since, 10)}, "wait": {strconv.Itoa(int(wait.Seconds()))}}
	_, err := c.do(ctx, c.timeout(RequestTimeout)+wait, http.MethodGet, "/v1/status/changes?"+q.Encode(), nil, nil, "", &v)
	return v, err
}

// Events is GET /v1/events.
type Events struct {
	Items           []resources.Event `json:"items"`
	LastSeq         int64             `json:"lastSeq"`
	TruncatedBefore *int64            `json:"truncatedBefore"`
}

// Events pulls events after seq.
func (c *Client) Events(ctx context.Context, after int64, limit int) (Events, error) {
	var v Events
	return v, c.getJSON(ctx, fmt.Sprintf("/v1/events?after=%d&limit=%d", after, limit), &v)
}

// PutResult is the answer to PUT /v1/resources.
type PutResult struct {
	Generation         int64  `json:"generation"`
	SpecDigest         string `json:"specDigest"`
	ObservedGeneration int64  `json:"observedGeneration"`
	Accepted           bool   `json:"accepted"`
}

// Envelope builds the request body for a resource: spec bytes are embedded
// verbatim (03 §2.2), under envelope version apiVersion.
func Envelope(apiVersion, kind, name, host string, gen int64, spec []byte) ([]byte, error) {
	if !json.Valid(spec) {
		return nil, errors.New("spec is not JSON")
	}
	env := resources.Envelope{APIVersion: apiVersion, Kind: kind,
		Metadata: resources.Metadata{Name: name, Host: host, Generation: gen}, Spec: json.RawMessage(spec)}
	return resources.EncodeEnvelope(env)
}

// PutResource sends a resource.
func (c *Client) PutResource(ctx context.Context, kind, name, host string, gen int64, spec []byte, digest string) (PutResult, error) {
	body, err := Envelope(c.apiVersion(), kind, name, host, gen, spec)
	if err != nil {
		return PutResult{}, err
	}
	var v PutResult
	hdr := http.Header{}
	resources.SetHeader(hdr, resources.HeaderSpecDigest, digest)
	_, err = c.Do(ctx, http.MethodPut, "/v1/resources/"+url.PathEscape(kind)+"/"+url.PathEscape(name), hdr,
		bytes.NewReader(body), "application/json; charset=utf-8", &v)
	return v, err
}

// ResourceView is GET /v1/resources/{kind}/{name}.
type ResourceView struct {
	Metadata   resources.Metadata `json:"metadata"`
	SpecDigest string             `json:"specDigest"`
	Spec       json.RawMessage    `json:"spec"`
	Status     json.RawMessage    `json:"status"`
	StatusSeq  int64              `json:"statusSeq"`
}

// GetResource reads one resource.
func (c *Client) GetResource(ctx context.Context, kind, name string) (ResourceView, error) {
	var v ResourceView
	return v, c.getJSON(ctx, "/v1/resources/"+url.PathEscape(kind)+"/"+url.PathEscape(name), &v)
}

// DeleteResource removes a Deleted/Retired resource, leaving a tombstone.
func (c *Client) DeleteResource(ctx context.Context, kind, name string) error {
	_, err := c.Do(ctx, http.MethodDelete, "/v1/resources/"+url.PathEscape(kind)+"/"+url.PathEscape(name), nil, nil, "", nil)
	return err
}

// PutSecret sends a secret version; body is {type, data}.
func (c *Client) PutSecret(ctx context.Context, name string, version int64, body []byte) (bool, error) {
	var v struct {
		Stored bool `json:"stored"`
	}
	_, err := c.sendJSON(ctx, http.MethodPut, fmt.Sprintf("/v1/secrets/%s/%d", url.PathEscape(name), version), body, &v)
	return v.Stored, err
}

// DeleteSecret removes an unreferenced secret version.
func (c *Client) DeleteSecret(ctx context.Context, name string, version int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("/v1/secrets/%s/%d", url.PathEscape(name), version), nil, nil, "", nil)
	return err
}

// SubmitAction posts an action body; the record is returned for 200 and 202.
func (c *Client) SubmitAction(ctx context.Context, body []byte) (resources.ActionRecord, error) {
	var v resources.ActionRecord
	_, err := c.sendJSON(ctx, http.MethodPost, "/v1/actions", body, &v)
	return v, err
}

// GetAction reads an action record.
func (c *Client) GetAction(ctx context.Context, id string) (resources.ActionRecord, error) {
	var v resources.ActionRecord
	return v, c.getJSON(ctx, "/v1/actions/"+url.PathEscape(id), &v)
}

// FirewallTransaction reads the pending transaction.
func (c *Client) FirewallTransaction(ctx context.Context) (json.RawMessage, error) {
	var v json.RawMessage
	return v, c.getJSON(ctx, "/v1/firewall/transaction", &v)
}

// CSR asks the agent for a new key and CSR.
func (c *Client) CSR(ctx context.Context) (string, error) {
	var v struct {
		CSR string `json:"csr"`
	}
	_, err := c.sendJSON(ctx, http.MethodPost, "/v1/pki/csr", map[string]any{}, &v)
	return v.CSR, err
}

// InstallCertificate installs a signed certificate.
func (c *Client) InstallCertificate(ctx context.Context, certPEM string) error {
	_, err := c.sendJSON(ctx, http.MethodPut, "/v1/pki/certificate", map[string]any{"certificate": certPEM}, nil)
	return err
}

// SetControllerPins replaces the accepted controller pins.
func (c *Client) SetControllerPins(ctx context.Context, pins []string) error {
	_, err := c.sendJSON(ctx, http.MethodPut, "/v1/pki/controller-pins", map[string]any{"pins": pins}, nil)
	return err
}

// Takeover announces a new epoch and returns the manifest.
func (c *Client) Takeover(ctx context.Context, controllerID string, epoch int64, reason string) (Manifest, error) {
	var v Manifest
	_, err := c.sendJSON(ctx, http.MethodPost, TakeoverPath,
		map[string]any{"controllerId": controllerID, "epoch": epoch, "reason": reason}, &v)
	return v, err
}

// PutArtifact uploads an agent binary.
func (c *Client) PutArtifact(ctx context.Context, sha256hex string, r io.Reader) error {
	_, err := c.do(ctx, c.timeout(UploadTimeout), http.MethodPut, "/v1/artifacts/"+sha256hex, nil, r, "application/octet-stream", nil)
	return err
}

// PutRelease stages a release.
func (c *Client) PutRelease(ctx context.Context, rel any) (json.RawMessage, error) {
	var v json.RawMessage
	_, err := c.sendJSON(ctx, http.MethodPut, "/v1/agent/release", rel, &v)
	return v, err
}

// ReleaseState is GET /v1/agent/release.
type ReleaseState struct {
	Running               json.RawMessage `json:"running"`
	LastConfirmed         json.RawMessage `json:"lastConfirmed"`
	Target                json.RawMessage `json:"target"`
	State                 string          `json:"state"`
	TrialRemainingSeconds *int64          `json:"trialRemainingSeconds"`
	LastFailure           json.RawMessage `json:"lastFailure"`
}

// GetRelease reads the release state.
func (c *Client) GetRelease(ctx context.Context) (ReleaseState, error) {
	var v ReleaseState
	return v, c.getJSON(ctx, "/v1/agent/release", &v)
}

// ConfirmRelease confirms a release in trial.
func (c *Client) ConfirmRelease(ctx context.Context, version, sha string) error {
	_, err := c.sendJSON(ctx, http.MethodPost, "/v1/agent/release/confirm", map[string]any{"version": version, "sha256": sha}, nil)
	return err
}

// IsUnknownRoute reports an agent that does not have the endpoint at all:
// Go's mux answers 404 or 405 without the JSON error body every handled
// request carries (03 §1.3). It tells an older agent from a NotFound
// answer about an object.
func IsUnknownRoute(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == "" && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed)
}

// WorkMetrics reads the work VM history of a tenant (03 §2.1); the body
// goes to the admin UI unchanged.
func (c *Client) WorkMetrics(ctx context.Context, name, rng string) (json.RawMessage, error) {
	var v json.RawMessage
	err := c.getJSON(ctx, "/v1/metrics/tenants/"+url.PathEscape(name)+"/work?range="+url.QueryEscape(rng), &v)
	return v, err
}
