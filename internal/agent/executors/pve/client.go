// Package pve is the agent's PVE executor (M1-04): a thin layer over
// go-proxmox's generic requests with certificate fingerprint pinning, short
// idle connections, no retries, and error classification (01 §6.4).
//
// The library's typed helpers are not used: several of them cannot send the
// parameters we need (lock-token, explicit zeros, clone description/pool,
// shutdown parameters; 07 §2.3). go-proxmox logging stays at its default
// error level: its debug level prints request bodies, which can carry
// secrets (CLAUDE.md rule 6).
package pve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	proxmox "github.com/luthermonson/go-proxmox"

	"claudam/internal/reconcile"
)

// Config configures the client.
type Config struct {
	Endpoint        string // https://127.0.0.1:8006
	Node            string
	TokenID         string // claudam-agent@pve!agent
	TokenSecret     string
	CertFingerprint string // SHA-256 of pveproxy's certificate, colon hex
	RequestTimeout  time.Duration
	// Poll overrides guest polling intervals (tests).
	Poll time.Duration
	// Record, when set, receives every GET response body (probe recording,
	// 06 M2). Only GETs are recorded; request bodies never are.
	Record func(path string, status int, body []byte)
}

type recordingTransport struct {
	next   http.RoundTripper
	record func(path string, status int, body []byte)
}

func (t *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err != nil || r.Method != http.MethodGet {
		return resp, err
	}
	b, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	if rerr == nil {
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		t.record(path, resp.StatusCode, b)
	}
	return resp, rerr
}

// Client talks to the local PVE API.
type Client struct {
	c    *proxmox.Client
	node string
	to   time.Duration
	pl   time.Duration
	// token is the API token id ("user@realm!name"): tasks it started are
	// the agent's own (04 §4.1).
	token string
}

func (c *Client) poll(d time.Duration) time.Duration {
	if c.pl > 0 {
		return c.pl
	}
	return d
}

// LoadToken reads /etc/claudam-agent/pve-token ("user@realm!id=secret").
func LoadToken(path string) (id, secret string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(b))
	i := strings.LastIndex(line, "=")
	if i <= 0 {
		return "", "", errors.New("pve-token: expected user@realm!id=secret")
	}
	return line[:i], line[i+1:], nil
}

// NormalizeFingerprint uppercases and colon-separates a hex fingerprint.
func NormalizeFingerprint(fp string) string {
	h := strings.ToUpper(strings.NewReplacer(":", "", " ", "").Replace(fp))
	var parts []string
	for i := 0; i+2 <= len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// New builds a client. The server certificate is accepted only if its
// SHA-256 fingerprint equals cfg.CertFingerprint.
func New(cfg Config) *Client {
	want := NormalizeFingerprint(cfg.CertFingerprint)
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // replaced by the fingerprint check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("pve: no server certificate")
			}
			sum := sha256.Sum256(raw[0])
			if got := NormalizeFingerprint(fmt.Sprintf("%x", sum[:])); got != want {
				return fmt.Errorf("pve: certificate fingerprint mismatch (got %s)", got)
			}
			return nil
		},
	}
	tr := &http.Transport{
		TLSClientConfig: tlsCfg,
		DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		// pveproxy closes idle keep-alive connections after 5 s (07 §2.1).
		IdleConnTimeout:     3 * time.Second,
		MaxIdleConnsPerHost: 2,
		ForceAttemptHTTP2:   false,
	}
	to := cfg.RequestTimeout
	if to <= 0 {
		to = 60 * time.Second
	}
	var rt http.RoundTripper = tr
	if cfg.Record != nil {
		rt = &recordingTransport{next: tr, record: cfg.Record}
	}
	hc := &http.Client{Transport: rt}
	base := strings.TrimSuffix(cfg.Endpoint, "/") + "/api2/json"
	pc := proxmox.NewClient(base, proxmox.WithHTTPClient(hc), proxmox.WithAPIToken(cfg.TokenID, cfg.TokenSecret),
		proxmox.WithUserAgent("claudam-agent"))
	return &Client{c: pc, node: cfg.Node, to: to, pl: cfg.Poll, token: cfg.TokenID}
}

// Node returns the node name.
func (c *Client) Node() string { return c.node }

// N builds a node path.
func (c *Client) N(format string, args ...any) string {
	return "/nodes/" + c.node + fmt.Sprintf(format, args...)
}

// ---------- error classification ----------

// APIError exposes PVE's HTTP error.
type APIError = proxmox.APIError

// StatusOf returns the HTTP status of a PVE error, or 0.
func StatusOf(err error) int {
	var ae *proxmox.APIError
	if errors.As(err, &ae) {
		return ae.StatusCode
	}
	return 0
}

// MessageOf returns PVE's error message, or err.Error().
func MessageOf(err error) string {
	var ae *proxmox.APIError
	if errors.As(err, &ae) {
		if ae.Message != "" {
			return ae.Message
		}
		return ae.Status
	}
	return err.Error()
}

// classify maps transport and API errors to reconcile classes.
func classify(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var re *reconcile.Error
	if errors.As(err, &re) {
		return err
	}
	var ae *proxmox.APIError
	if errors.As(err, &ae) {
		msg := MessageOf(err)
		switch {
		case ae.StatusCode == http.StatusUnauthorized || ae.StatusCode == http.StatusForbidden:
			return reconcile.Wrap(reconcile.ClassGlobal, "TokenInvalid", err)
		case strings.Contains(msg, "Read-only file system"):
			return reconcile.Wrap(reconcile.ClassGlobal, "ConfigFSReadOnly", err)
		case strings.Contains(msg, "is locked"):
			return reconcile.Wrap(reconcile.ClassInProgress, "InProgress", err)
		case ae.StatusCode == 595 || ae.StatusCode == 596:
			return reconcile.Wrap(reconcile.ClassGlobal, "APIUnreachable", err)
		}
		return reconcile.Wrap(reconcile.ClassTransient, "", err)
	}
	// Transport failure: connection refused, reset, TLS, timeout.
	return reconcile.Wrap(reconcile.ClassGlobal, "APIUnreachable", err)
}

// IsNotFound reports whether a PVE error means the object does not exist.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := MessageOf(err)
	return strings.Contains(msg, "does not exist") || strings.Contains(msg, "No such") ||
		strings.Contains(msg, "no such") || StatusOf(err) == http.StatusNotFound
}

// ---------- generic requests ----------

// Params is a request parameter set; values are sent as JSON. Zero values
// are sent explicitly.
type Params map[string]any

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func (c *Client) ctx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.to)
}

// Get performs a GET with optional query parameters, decoding "data" into out.
func (c *Client) Get(ctx context.Context, path string, q url.Values, out any) error {
	ctx, cancel := c.ctx(ctx)
	defer cancel()
	return classify(c.c.Get(ctx, withQuery(path, q), out))
}

// Post performs a POST with JSON parameters.
func (c *Client) Post(ctx context.Context, path string, p Params, out any) error {
	ctx, cancel := c.ctx(ctx)
	defer cancel()
	var d any
	if p != nil {
		d = map[string]any(p)
	}
	return classify(c.c.Post(ctx, path, d, out))
}

// Put performs a PUT with JSON parameters.
func (c *Client) Put(ctx context.Context, path string, p Params, out any) error {
	ctx, cancel := c.ctx(ctx)
	defer cancel()
	var d any
	if p != nil {
		d = map[string]any(p)
	}
	return classify(c.c.Put(ctx, path, d, out))
}

// Delete performs a DELETE with query parameters.
func (c *Client) Delete(ctx context.Context, path string, q url.Values, out any) error {
	ctx, cancel := c.ctx(ctx)
	defer cancel()
	return classify(c.c.Delete(ctx, withQuery(path, q), out))
}

// Upload sends a multipart upload (config ISO) and returns the task UPID.
// The name travels only as the file part's filename attribute: pveproxy
// reads no field but content and the checksum pair ahead of the file, and
// a "filename" field (as go-proxmox's UploadWithName sends) gets a bare
// 400 (07 §2.1, §2.10).
func (c *Client) Upload(ctx context.Context, storage, content, filename string, data []byte) (string, error) {
	var upid string
	err := c.c.UploadReader(c.N("/storage/%s/upload", storage), map[string]string{"content": content},
		filename, strings.NewReader(string(data)), int64(len(data)), &upid)
	return upid, classify(err)
}

// ---------- values ----------

// Str converts a decoded JSON value into its PVE string form.
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "1"
		}
		return "0"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// StrMap converts a decoded object to string values.
func StrMap(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = Str(v)
	}
	return out
}

// Int converts a decoded JSON value to int64.
func Int(v any) int64 {
	n, _ := strconv.ParseInt(Str(v), 10, 64)
	return n
}

// SortedKeys returns the sorted keys of a map.
func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------- tasks ----------

// TaskStatus implements reconcile.TaskClient.
func (c *Client) TaskStatus(ctx context.Context, upid string) (reconcile.TaskState, error) {
	node := c.node
	if parts := strings.Split(upid, ":"); len(parts) > 2 {
		node = parts[1]
	}
	var st map[string]any
	err := c.Get(ctx, "/nodes/"+node+"/tasks/"+url.PathEscape(upid)+"/status", nil, &st)
	if err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassTransient && IsNotFound(err) {
			return reconcile.TaskState{NotFound: true}, nil
		}
		return reconcile.TaskState{}, err
	}
	if Str(st["status"]) == "running" {
		return reconcile.TaskState{Running: true}, nil
	}
	return reconcile.TaskState{ExitStatus: Str(st["exitstatus"])}, nil
}

// TaskInfo is an entry of the node task list.
type TaskInfo struct {
	UPID      string
	Type      string
	ID        string
	StartTime int64
	Running   bool
	Status    string
	// User started the task; for API tokens PVE splits "user!name" into
	// User and TokenID (07 §2.15).
	User    string
	TokenID string
}

// Tasks lists node tasks with the given filters (vmid, source, typefilter,
// since); empty values are omitted.
func (c *Client) Tasks(ctx context.Context, vmid, source, typefilter string, since int64) ([]TaskInfo, error) {
	q := url.Values{}
	if vmid != "" {
		q.Set("vmid", vmid)
	}
	if source != "" {
		q.Set("source", source)
	}
	if typefilter != "" {
		q.Set("typefilter", typefilter)
	}
	if since > 0 {
		q.Set("since", strconv.FormatInt(since, 10))
	}
	var raw []map[string]any
	if err := c.Get(ctx, c.N("/tasks"), q, &raw); err != nil {
		return nil, err
	}
	out := make([]TaskInfo, 0, len(raw))
	for _, m := range raw {
		t := TaskInfo{UPID: Str(m["upid"]), Type: Str(m["type"]), ID: Str(m["id"]), StartTime: Int(m["starttime"]), Status: Str(m["status"]),
			User: Str(m["user"]), TokenID: Str(m["tokenid"])}
		// PVE fills the status of a running task in the active list
		// with "RUNNING" (07 §2.15).
		t.Running = m["endtime"] == nil && (t.Status == "" || strings.EqualFold(t.Status, "running"))
		out = append(out, t)
	}
	return out, nil
}

// BulkGuestTasks reports PVE's own start or stop of all guests (04 §4.7):
// whether a startall started at or after since, and whether a startall
// or stopall is running now.
func (c *Client) BulkGuestTasks(ctx context.Context, since int64) (startallSeen, running bool, err error) {
	starts, err := c.Tasks(ctx, "", "all", "startall", since)
	if err != nil {
		return false, false, err
	}
	for _, t := range starts {
		startallSeen = true
		running = running || t.Running
	}
	stops, err := c.Tasks(ctx, "", "active", "stopall", 0)
	if err != nil {
		return false, false, err
	}
	for _, t := range stops {
		running = running || t.Running
	}
	return startallSeen, running, nil
}

// ActiveTasksFor lists running tasks targeting a VMID.
func (c *Client) ActiveTasksFor(ctx context.Context, vmid int) ([]TaskInfo, error) {
	return c.Tasks(ctx, strconv.Itoa(vmid), "active", "", 0)
}
