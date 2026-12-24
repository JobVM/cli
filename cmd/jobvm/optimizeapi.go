// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// consoleAPI is a client of the optimizer tool API of the controller
// console: POST /console/api/optimize/v1/TOOL with the header
// "Authorization: Bearer <console token>" (docs/optimize.md, "Faces").
// The rules engine and the findings store run in the controller. The CLI
// never prints the token.
type consoleAPI struct {
	Base  string // the controller URL, without /console
	Token string
	HTTP  *http.Client
}

// optimizeTarget finds the console API of an install. --console-url or
// JOBVM_CONSOLE_URL sets the URL, JOBVM_CONSOLE_TOKEN the token. Else, on
// GCP, the URL is the URL of the Cloud Run service and the token comes
// from Secret Manager (the secret NAME-console-token, with your Google
// credentials). Tests replace it.
var optimizeTarget = func(ctx context.Context, c common, consoleURL string) (*consoleAPI, error) {
	base := strings.TrimRight(firstNonEmpty(consoleURL, firstEnv("JOBVM_CONSOLE_URL")), "/")
	base = strings.TrimSuffix(base, "/console")
	tok := firstEnv("JOBVM_CONSOLE_TOKEN")
	if base == "" || tok == "" {
		if c.provider != "gcp" {
			return nil, errors.New("set --console-url (or JOBVM_CONSOLE_URL) and JOBVM_CONSOLE_TOKEN: the optimizer runs in the controller console")
		}
		api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
		if err != nil {
			return nil, err
		}
		u, t, err := gcpdoctor.ConsoleAccess(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
		if err != nil {
			return nil, fmt.Errorf("the optimizer runs in the controller console: %w", err)
		}
		if base == "" {
			base = u
		}
		if tok == "" {
			tok = t
		}
	}
	if err := checkConsoleURL(base); err != nil {
		return nil, err
	}
	return &consoleAPI{Base: base, Token: tok, HTTP: &http.Client{Timeout: 2 * time.Minute}}, nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// checkConsoleURL refuses a URL that would send the console token in
// clear text: only https, or http to a loopback address.
func checkConsoleURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return fmt.Errorf("console URL %q: want https://HOST", s)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("console URL %q: want https (the console token must not go in clear text)", s)
}

// post sends one call to the tool API. An error answer of the API is an
// *optimizewire.ToolError.
func (c *consoleAPI) post(ctx context.Context, tool string, body []byte) (json.RawMessage, error) {
	u := c.Base + "/console/api/optimize/v1/" + url.PathEscape(tool)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	progress.Say(ctx, "asks the controller")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("optimizer API: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("optimizer API: %w", err)
	}
	if resp.StatusCode == http.StatusOK {
		return bytes.TrimSpace(b), nil
	}
	var e struct {
		Error *optimizewire.ToolError `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error == nil || e.Error.Code == "" {
		if resp.StatusCode == http.StatusNotFound {
			// The console answers a plain 404 when it has no token.
			return nil, fmt.Errorf("optimizer API: HTTP 404 from %s: is the console on (Terraform enable_console = true)?", c.Base)
		}
		return nil, fmt.Errorf("optimizer API: HTTP %d", resp.StatusCode)
	}
	switch e.Error.Code {
	case "unauthorized":
		return nil, fmt.Errorf("optimizer API: the console refused the token (HTTP 401): %s", e.Error.Message)
	case "off":
		return nil, fmt.Errorf("optimizer API: %s (the controller has no optimizer: it needs the state bucket and the event reader)", e.Error.Message)
	}
	return nil, e.Error
}

// Call runs one tool of the API. It returns the result envelope.
func (c *consoleAPI) Call(ctx context.Context, tool string, args any) (json.RawMessage, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return c.post(ctx, tool, b)
}

// envelopeData decodes the data of a result envelope into v and returns the
// truncated flag of the envelope.
func envelopeData(env json.RawMessage, v any) (truncated bool, err error) {
	var e struct {
		Truncated bool            `json:"truncated"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(env, &e); err != nil {
		return false, fmt.Errorf("optimizer API: bad answer: %w", err)
	}
	if err := json.Unmarshal(e.Data, v); err != nil {
		return false, fmt.Errorf("optimizer API: bad answer data: %w", err)
	}
	return e.Truncated, nil
}

// SetStatus changes the status of a finding (POST .../v1/status).
func (c *consoleAPI) SetStatus(ctx context.Context, id, status, reason string) (*optimizewire.Record, error) {
	b, err := json.Marshal(map[string]string{"id": id, "status": status, "reason": reason})
	if err != nil {
		return nil, err
	}
	raw, err := c.post(ctx, "status", b)
	if err != nil {
		return nil, err
	}
	var r optimizewire.Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("optimizer API: bad answer: %w", err)
	}
	return &r, nil
}

// GetInsightsFindings calls GET /console/api/insights/findings on the
// controller (opt-in Terraform variable insights_findings). It never
// prints the console token.
func (c *consoleAPI) GetInsightsFindings(ctx context.Context, days, limit int, rule, repo string) (optimizewire.FactsReport, error) {
	q := url.Values{}
	if days > 0 {
		q.Set("days", strconv.Itoa(days))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if rule != "" {
		q.Set("rule", rule)
	}
	if repo != "" {
		q.Set("repo", repo)
	}
	u := c.Base + "/console/api/insights/findings"
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return optimizewire.FactsReport{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	progress.Say(ctx, "asks the controller")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return optimizewire.FactsReport{}, fmt.Errorf("insights API: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return optimizewire.FactsReport{}, fmt.Errorf("insights API: %w", err)
	}
	if resp.StatusCode == http.StatusOK {
		var rep optimizewire.FactsReport
		if err := json.Unmarshal(bytes.TrimSpace(b), &rep); err != nil {
			return optimizewire.FactsReport{}, fmt.Errorf("insights API: bad answer: %w", err)
		}
		if rep.Findings == nil {
			rep.Findings = []optimizewire.Finding{}
		}
		return rep, nil
	}
	var e struct {
		Error *optimizewire.ToolError `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error == nil || e.Error.Code == "" {
		if resp.StatusCode == http.StatusNotFound {
			return optimizewire.FactsReport{}, fmt.Errorf("insights API: HTTP 404 from %s: is the console on (Terraform enable_console = true)?", c.Base)
		}
		return optimizewire.FactsReport{}, fmt.Errorf("insights API: HTTP %d", resp.StatusCode)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound && e.Error.Code == "not_found":
		return optimizewire.FactsReport{}, fmt.Errorf("insights API: %s (set insights_findings = true with insights = true and enable_console = true in Terraform, or omit --source findings to read the BigQuery views directly)", e.Error.Message)
	case e.Error.Code == "unauthorized":
		return optimizewire.FactsReport{}, fmt.Errorf("insights API: the console refused the token (HTTP 401): %s", e.Error.Message)
	}
	return optimizewire.FactsReport{}, e.Error
}

// OpenPR asks the controller to open a draft pull request for a finding
// or stored proposal (POST .../v1/open_pr). The controller must have
// optimizer_pull_requests = true (off by default).
func (c *consoleAPI) OpenPR(ctx context.Context, findingID, proposalID, path string) (*optimizewire.OpenPRResult, error) {
	in := map[string]string{"finding_id": findingID}
	if proposalID != "" {
		in["proposal_id"] = proposalID
	}
	if path != "" {
		in["path"] = path
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	raw, err := c.post(ctx, "open_pr", b)
	if err != nil {
		return nil, err
	}
	var r optimizewire.OpenPRResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("optimizer API: bad answer: %w", err)
	}
	return &r, nil
}
