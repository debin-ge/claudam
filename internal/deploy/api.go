package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// apiClient calls claudam-control's API on the host through an SSH port
// forward to 127.0.0.1:7080, with the admin token; the Host header is the
// local name 127.0.0.1:7080 (03 §4.1, 09 §13.3).
type apiClient struct {
	hc    *http.Client
	token string
}

// APIError is an error answer of claudam-control (03 §1.3).
type APIError struct {
	Status  int
	Code    string
	Message string
	Field   string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("claudam-control answered %d", e.Status)
	}
	return fmt.Sprintf("claudam-control answered %d %s: %s", e.Status, e.Code, e.Message)
}

func (d *Deployer) api(token string) *apiClient {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.Remote.DialContext(ctx, "tcp", localAPI)
		},
		DisableKeepAlives: true,
	}
	return &apiClient{hc: &http.Client{Transport: tr, Timeout: 3 * time.Minute}, token: token}
}

// do sends a JSON request; out receives the JSON answer of a 2xx.
func (a *apiClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+localAPI+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.hc.Do(req)
	if err != nil {
		// The error names the URL, never the token.
		return fmt.Errorf("%s %s through the SSH forward: %w", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		field, _ := e.Error.Details["field"].(string)
		return &APIError{Status: res.StatusCode, Code: e.Error.Code, Message: e.Error.Message, Field: field}
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return nil
}

// controller is status/brief's controller object (03 §4.9).
type controller struct {
	ID         string          `json:"id"`
	Epoch      int64           `json:"epoch"`
	EpochLabel string          `json:"epochLabel"`
	ReadOnly   json.RawMessage `json:"readOnly"`
	Version    string          `json:"version"`
}

// readOnly is the read-only reason, or "" when writable.
func (c controller) readOnly() string {
	var s string
	if json.Unmarshal(c.ReadOnly, &s) == nil {
		return s
	}
	var b bool
	if json.Unmarshal(c.ReadOnly, &b) == nil && b {
		return "read-only"
	}
	return ""
}

func (a *apiClient) brief(ctx context.Context) (controller, error) {
	var r struct {
		Controller controller `json:"controller"`
	}
	err := a.do(ctx, "GET", "/api/v1/status/brief", nil, &r)
	return r.Controller, err
}

// localToken reads the admin token from the local copy of the key
// directory (KEYS/admin.token, 09 §11).
func (d *Deployer) localToken() (string, error) {
	b, err := os.ReadFile(filepath.Join(d.Cfg.Keys, "admin.token"))
	if err != nil {
		return "", fmt.Errorf("the admin token of the local key directory copy (KEYS): %w", err)
	}
	t := strings.TrimSpace(string(b))
	if len(t) < 32 {
		return "", errors.New("KEYS/admin.token does not hold a token")
	}
	return t, nil
}
