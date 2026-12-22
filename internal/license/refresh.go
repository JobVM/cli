// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
	"time"
)

// DefaultURL is the default refresh endpoint.
const DefaultURL = "https://license.jobvm.dev/v1/lease"

// RefreshTimeout limits one refresh call.
const RefreshTimeout = 15 * time.Second

// The error codes of the license server (Lease format v1).
const (
	CodeUnknown        = "unknown"
	CodeEnded          = "ended"
	CodeCloneSuspected = "clone_suspected"
	CodeRateLimited    = "rate_limited"
	CodeBadRequest     = "bad_request"
	// CodeInstallLimit: the license has its largest number of active
	// installs, and this install is a new one. The current lease (if
	// any) stays; the next try is the next day.
	CodeInstallLimit = "install_limit"
)

// Local error codes of a refresh.
const (
	CodeNetwork  = "network"   // no answer (DNS, connect, timeout)
	CodeBadReply = "bad_reply" // an answer with no lease and no known code
	CodeBadLease = "bad_lease" // the lease does not verify or is for another install
	CodeChain    = "chain"     // prev is not the current lease_id
)

var serverCodes = []string{CodeUnknown, CodeEnded, CodeCloneSuspected, CodeRateLimited, CodeBadRequest, CodeInstallLimit}

// CheckURL checks the URL of the license server. The refresh sends the
// license ID, which is a credential, so the URL must use https. Only a
// loopback host (localhost, 127.0.0.1, ::1) may use http, for tests.
func CheckURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("license server URL %q: not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil
		}
		return fmt.Errorf("license server URL %q: http is allowed only for localhost; use https", raw)
	}
	return fmt.Errorf("license server URL %q: want https", raw)
}

// Request is the body of the refresh POST. It is the full list of the
// data that the refresh sends (docs/license.md).
type Request struct {
	InstallID string `json:"install_id"`
	LicenseID string `json:"license_id"`
	LeaseID   string `json:"lease_id"` // the current lease; empty: none
	Version   string `json:"version"`
	JobsMonth int64  `json:"jobs_month"`
	// OrgHashes are Hash(license_id, org ID) of the GitHub accounts that
	// had a job on this install in the last 30 days (at most MaxOrgs).
	OrgHashes []string `json:"org_hashes"`
	// ProjectHash is Hash(license_id, the cloud project ID), or of the
	// install ID on a home lab.
	ProjectHash string `json:"project_hash"`
}

// Hash returns the hex SHA-256 of "<license_id>:<value>". The server can
// count distinct values per license, but cannot learn the value.
func Hash(licenseID, value string) string {
	h := sha256.Sum256([]byte(licenseID + ":" + value))
	return hex.EncodeToString(h[:])
}

// reply is the JSON answer of the server: a new lease, or an error code.
type reply struct {
	Lease string `json:"lease"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

var errRedirect = errors.New("license: the license server sent a redirect; not followed")

// Client sends the refresh.
type Client struct {
	URL  string       // empty: DefaultURL
	HTTP *http.Client // nil: a client with RefreshTimeout
}

// Refresh sends one refresh request. It returns the new lease token, or
// an error code (a server code, CodeNetwork, CodeBadReply or "http_NNN")
// and an error. It never returns the token in an error text.
func (c Client) Refresh(ctx context.Context, req Request) (token, code string, err error) {
	url := c.URL
	if url == "" {
		url = DefaultURL
	}
	if err := CheckURL(url); err != nil {
		return "", CodeBadReply, err
	}
	// No redirect: a 307 or 308 answer would send the body, with the
	// license ID, to another URL, also an http URL that CheckURL refuses
	// (review 2026-12-14, F-12). A copy of c.HTTP gets the same rule.
	hc := &http.Client{Timeout: RefreshTimeout}
	if c.HTTP != nil {
		cp := *c.HTTP
		hc = &cp
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	ctx, cancel := context.WithTimeout(ctx, RefreshTimeout)
	defer cancel()
	body, _ := json.Marshal(req)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", CodeBadReply, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	// No version: the body has it (docs/license.md).
	r.Header.Set("User-Agent", "jobvm-controller")
	resp, err := hc.Do(r)
	if errors.Is(err, errRedirect) {
		return "", CodeBadReply, fmt.Errorf("license refresh: %w", errRedirect)
	}
	if err != nil {
		return "", CodeNetwork, fmt.Errorf("license refresh: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", CodeNetwork, fmt.Errorf("license refresh: read the answer: %w", err)
	}
	var rp reply
	text := strings.TrimSpace(string(b))
	if strings.HasPrefix(text, Prefix) {
		rp.Lease = text
	} else {
		_ = json.Unmarshal(b, &rp)
	}
	if rp.Error == "" {
		rp.Error = rp.Code
	}
	for _, c := range serverCodes {
		if rp.Error == c {
			return "", c, fmt.Errorf("license refresh: the server says %s (HTTP %d)", c, resp.StatusCode)
		}
	}
	if resp.StatusCode/100 == 2 && strings.HasPrefix(rp.Lease, Prefix) {
		return rp.Lease, "", nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", CodeRateLimited, fmt.Errorf("license refresh: HTTP 429")
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Sprintf("http_%d", resp.StatusCode), fmt.Errorf("license refresh: HTTP %d", resp.StatusCode)
	}
	return "", CodeBadReply, fmt.Errorf("license refresh: the answer has no lease and no known error code")
}

// retryable tells if a refresh error code is worth a retry within hours.
// The server codes (also rate_limited: 10 requests per hour and install)
// wait for the next day.
func retryable(code string) bool {
	for _, c := range serverCodes {
		if code == c {
			return false
		}
	}
	return code != CodeBadLease && code != CodeChain
}

// lostAnswer tells if the answer of a refresh may be lost: no answer, or
// a server error. The server sends the same lease again for the same
// request within 1 hour, so one retry with the same request is safe.
func lostAnswer(code string) bool {
	return code == CodeNetwork || strings.HasPrefix(code, "http_5")
}
