// Package router is a small client for the 9router management API
// (the same /api/* routes the 9router dashboard and CLI use).
package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxBody caps a 9router response; catalogs are a few hundred KiB.
const maxBody = 8 << 20

// Client talks to one 9router instance.
type Client struct {
	Base  string // e.g. http://127.0.0.1:20128
	Token string // 9router CLI token (x-9r-cli-token)
	// APIKey is sent only to /v1/* when 9router requires an API key there
	// (the CLI token is then rejected for /v1); never to the management API.
	APIKey string
	HTTP   *http.Client
}

// New returns a client with a sane timeout.
func New(base, token string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), Token: token, HTTP: &http.Client{Timeout: 90 * time.Second}}
}

// CLIToken derives the token the 9router CLI sends in x-9r-cli-token:
// sha256(machine-id + "9r-cli-auth" + cli-secret)[:16], both files under the
// 9router data dir (default ~/.9router). Only the user running 9router can read them.
func CLIToken(dataDir string) (string, error) {
	read := func(p string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dataDir, p))
		if err != nil {
			return "", fmt.Errorf("read 9router %s: %w", p, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	id, err := read("machine-id")
	if err != nil {
		return "", err
	}
	secret, err := read(filepath.Join("auth", "cli-secret"))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(id + "9r-cli-auth" + secret))
	return hex.EncodeToString(sum[:])[:16], nil
}

// Do sends body (JSON, may be nil) and decodes the answer into out (may be nil).
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("x-9r-cli-token", c.Token)
	}
	if c.APIKey != "" && strings.HasPrefix(path, "/v1/") {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("9router unreachable at %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBody {
		return errors.New("9router response too large")
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		msg := http.StatusText(resp.StatusCode)
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			if strings.HasPrefix(path, "/v1/") {
				msg += " (9router may require an API key for /v1: set NINEROUTERMCP_ROUTER_API_KEY)"
			} else {
				msg += " (check -data-dir / NINEROUTERMCP_ROUTER_TOKEN)"
			}
		}
		return fmt.Errorf("9router: HTTP %d: %s", resp.StatusCode, msg)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode 9router %s %s: %w", method, path, err)
	}
	return nil
}
