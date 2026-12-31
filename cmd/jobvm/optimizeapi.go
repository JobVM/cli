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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/textcut"
	jobvmversion "github.com/jobvm/cli/internal/version"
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
	// Exclude are the repositories that the controller leaves out of the
	// answers (jobvm mcp --exclude).
	Exclude []string
}

// optimizeTarget finds the console API of an install. --console-url or
// JOBVM_CONSOLE_URL sets the URL, JOBVM_CONSOLE_TOKEN the token. Else, on
// GCP, the URL is the URL of the Cloud Run service and the token comes
// from Secret Manager (the secret NAME-console-token, with your Google
// credentials). A token from Secret Manager goes only to an address of that
// service (errOtherConsole), and a token of the environment only to an address
// of the user (errTokenAlone). Tests replace it.
var optimizeTarget = func(ctx context.Context, c common, consoleURL string) (*consoleAPI, error) {
	return consoleTarget(ctx, c, consoleURL, func() (gcpdoctor.API, error) { return gcpdoctor.NewHTTPAPI(ctx, c.project) })
}

// consoleTarget is optimizeTarget with the cloud API of the command.
func consoleTarget(ctx context.Context, c common, consoleURL string, cloud func() (gcpdoctor.API, error)) (*consoleAPI, error) {
	base := strings.TrimRight(firstNonEmpty(consoleURL, firstEnv("JOBVM_CONSOLE_URL")), "/")
	base = strings.TrimSuffix(base, "/console")
	tok := firstEnv("JOBVM_CONSOLE_TOKEN")
	if base == "" || tok == "" {
		if c.provider != "gcp" {
			return nil, errors.New("set --console-url (or JOBVM_CONSOLE_URL) and JOBVM_CONSOLE_TOKEN: the controller console has the data")
		}
		if tok != "" {
			return nil, errTokenAlone{c.project}
		}
		api, err := cloud()
		if err != nil {
			return nil, err
		}
		u, t, err := gcpdoctor.ConsoleAccessAt(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region}, base)
		if err != nil {
			if errors.Is(err, gcpdoctor.ErrConsoleOff) {
				return nil, errConsoleOff{err}
			}
			if errors.Is(err, gcpdoctor.ErrOtherConsole) {
				return nil, errOtherConsole{base, c.project}
			}
			return nil, fmt.Errorf("the controller console has the data: %w", err)
		}
		if base == "" {
			base = u
		}
		tok = t
	}
	if err := checkConsoleURL(base); err != nil {
		return nil, err
	}
	return &consoleAPI{Base: base, Token: tok, HTTP: consoleHTTPClient()}, nil
}

func consoleHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect from https to %s (the console token must not go in clear text)", req.URL.Scheme)
			}
			return checkConsoleURL(req.URL.String())
		},
	}
}

// errOtherConsole is wrong input: the token of the project is not for the
// address of the user.
type errOtherConsole struct{ base, project string }

func (e errOtherConsole) Error() string {
	return fmt.Sprintf("the console address %s is not an address of the install in the project %s, so the CLI does not send the token of this install to it. "+
		"Set JOBVM_CONSOLE_TOKEN to the token of that console, or remove JOBVM_CONSOLE_URL and --console-url", textcut.Printable(e.base), e.project)
}

// errTokenAlone is wrong input: a token with no address can be of an install
// other than the one of the project.
type errTokenAlone struct{ project string }

func (e errTokenAlone) Error() string {
	return fmt.Sprintf("JOBVM_CONSOLE_TOKEN is set, but no console address is set. The token can be of another install, so the CLI does not send it to the install in the project %s. "+
		"Set JOBVM_CONSOLE_URL (or --console-url) to the console of this token, or remove JOBVM_CONSOLE_TOKEN to use the token from Secret Manager", e.project)
}

// targetCode is the exit code for an error of optimizeTarget.
func targetCode(err error) int {
	if errors.As(err, new(errOtherConsole)) || errors.As(err, new(errTokenAlone)) {
		return 2
	}
	return 1
}

// errConsoleOff is the error of a command that needs the console, when the
// controller does not serve it.
type errConsoleOff struct{ err error }

func (e errConsoleOff) Unwrap() error { return e.err }

func (errConsoleOff) Error() string {
	return `this command needs the JobVM console, and the console of this install is off.
To turn it on:
  1. Set enable_console = true in main.tf.
  2. Run terraform apply (or tofu apply).
These commands work without the console: jobvm status, jobvm doctor,
jobvm logs JOB, jobvm cost, jobvm spend status, jobvm events, jobvm timeline.`
}

// notServed is the error for a plain 404: the controller does not have the
// address. It asks the controller for its version, so the error names the
// one cause and its fix.
func (c *consoleAPI) notServed(ctx context.Context, what string) error {
	v := gcpdoctor.ControllerVersion(ctx, c.HTTP, c.Base)
	have, err := jobvmversion.Parse(v)
	if want, werr := jobvmversion.Parse(version); err == nil && werr == nil && jobvmversion.Compare(have, want) < 0 {
		return fmt.Errorf("the controller has JobVM %s, and this command needs a newer version (the CLI has %s). To see the upgrade steps, run: jobvm upgrade --to %s", v, version, version)
	}
	if err != nil {
		v = "not known"
	}
	return fmt.Errorf("%s: HTTP 404 from %s: the console is off, or the controller (version: %s) is older than this CLI (version: %s). Make sure that main.tf has enable_console = true. Then compare the versions: jobvm version --project PROJECT", what, c.Base, v, version)
}

// reUnknownParam finds the parameter that a controller refused because it does
// not know the name: of the console API, and of the optimizer API.
var reUnknownParam = regexp.MustCompile(`no parameter "([a-z_]+)"|unknown field "(ignore_markers|no_marker)"`)

// tooOld explains the error of a controller that does not know an option of
// this CLI. Another error stays.
func (c *consoleAPI) tooOld(ctx context.Context, e *optimizewire.ToolError) error {
	m := reUnknownParam.FindStringSubmatch(e.Message)
	if m == nil {
		return e
	}
	flag := "--" + strings.ReplaceAll(m[1]+m[2], "_", "-")
	v := gcpdoctor.ControllerVersion(ctx, c.HTTP, c.Base)
	if v == "" {
		v = "not known"
	}
	return &optimizewire.ToolError{Code: e.Code, Message: fmt.Sprintf("the controller (version: %s) does not know the option %s of this CLI (version: %s). Leave it out, or upgrade the controller: jobvm upgrade", v, flag, version)}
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
	return c.do(req, "optimizer API")
}

// do sends a request of the API what with the token, and reads the answer.
func (c *consoleAPI) do(req *http.Request, what string) (json.RawMessage, error) {
	req.Header.Set("Authorization", "Bearer "+c.Token)
	progress.Say(req.Context(), "asks the controller")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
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
			return nil, c.notServed(req.Context(), what)
		}
		return nil, fmt.Errorf("%s: HTTP %d", what, resp.StatusCode)
	}
	switch e.Error.Code {
	case "invalid_argument":
		return nil, c.tooOld(req.Context(), e.Error)
	case "unauthorized":
		return nil, fmt.Errorf("%s: the console refused the token (HTTP 401): %s", what, e.Error.Message)
	case "off":
		if what == consoleAPIName {
			return nil, e.Error
		}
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
func (c *consoleAPI) SetStatus(ctx context.Context, id, status, reason string, noMarker bool) (*optimizewire.StatusResult, error) {
	in := map[string]any{"id": id, "status": status, "reason": reason}
	if noMarker {
		in["no_marker"] = true // an older controller refuses a name that it does not know
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	raw, err := c.post(ctx, "status", b)
	if err != nil {
		return nil, err
	}
	var r optimizewire.StatusResult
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
			return optimizewire.FactsReport{}, c.notServed(ctx, "insights API")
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
func (c *consoleAPI) OpenPR(ctx context.Context, findingID, proposalID, path string, noMarker bool) (*optimizewire.OpenPRResult, error) {
	in := map[string]any{"finding_id": findingID}
	if noMarker {
		in["no_marker"] = true
	}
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
