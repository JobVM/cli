// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"time"
)

// DefaultURL is the telemetry endpoint of the JobVM server.
// It is a path on the license server (the same Cloudflare Worker as
// license.jobvm.dev, jobvm-licensing). The host telemetry.jobvm.dev was
// the old default; it has no DNS record (E14).
const DefaultURL = "https://license.jobvm.dev/v1/telemetry"

// CheckURL checks the telemetry endpoint. The payload has the install
// and license identity, so the URL must use https. Only a loopback host
// (localhost, 127.0.0.1, ::1) may use http, for a test server. It is the
// rule of the license server URL (license.CheckURL).
func CheckURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("telemetry URL %q: not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil
		}
		return fmt.Errorf("telemetry URL %q: http is allowed only for localhost; use https", raw)
	}
	return fmt.Errorf("telemetry URL %q: want https", raw)
}

// SendTimeout limits one send (connect, request and answer).
const SendTimeout = 10 * time.Second

// Client sends one payload. It is a small HTTP helper of its own: it does
// not follow redirects, sends no cookie and no credential, and reads at
// most 4 KiB of the answer.
type Client struct {
	URL     string
	HTTP    *http.Client // nil: a client with SendTimeout
	Timeout time.Duration
	// UserAgent is the User-Agent header. Empty: "jobvm-controller".
	UserAgent string
}

var errRedirect = errors.New("vendortel: the server sent a redirect; not followed")

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{
		Timeout:       c.timeout(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return SendTimeout
}

// Send posts the body without a proof. It returns the HTTP status and
// the error code of the server ({"error": "..."}), or "network" when no
// answer came.
func (c *Client) Send(ctx context.Context, body []byte) (int, string, error) {
	return c.SendProof(ctx, body, "")
}

// SendProof is Send with the value of ProofHeader (Proof). An empty
// proof sends no header.
func (c *Client) SendProof(ctx context.Context, body []byte, proof string) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "bad_url", err
	}
	req.Header.Set("Content-Type", "application/json")
	ua := c.UserAgent
	if ua == "" {
		ua = "jobvm-controller"
	}
	req.Header.Set("User-Agent", ua)
	if proof != "" {
		req.Header.Set(ProofHeader, proof)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return 0, "network", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, "", nil
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	code := e.Error
	if !reasonRE.MatchString(code) {
		code = fmt.Sprintf("http_%d", resp.StatusCode)
	}
	return resp.StatusCode, code, fmt.Errorf("vendortel: the server answered %d (%s)", resp.StatusCode, code)
}
