// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package doctor has the GCP checks for the jobvm CLI, and the GCP parts of
// "jobvm status" and "jobvm logs". All calls are read-only.
package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"

	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/providers/gcp/gclient"
)

// API is a JSON REST client for Google APIs. Post is used only for
// read-only methods (getIamPolicy, entries:list).
type API interface {
	Get(ctx context.Context, url string, out any) error
	Post(ctx context.Context, url string, in, out any) error
}

// HTTPError is a non-2xx answer.
type HTTPError struct {
	Code int
	Msg  string
	// Reason is the reason of the first ErrorInfo detail, for example
	// USER_PROJECT_DENIED. "": the answer has no ErrorInfo.
	Reason string
	// Permission is the IAM permission that the caller does not have, for
	// example storage.buckets.get. "": the answer names none.
	Permission string
}

// permissionRE finds the name of an IAM permission in an error message. A
// host name has the same form (deniedPermission drops it).
var permissionRE = regexp.MustCompile(`(?:^|[\s'"(])([a-z][A-Za-z]*(?:\.[A-Za-z]+){2,})(?:$|[\s'").,;])`)

// deniedPermission returns the first IAM permission that msg names, or "".
func deniedPermission(msg string) string {
	for _, m := range permissionRE.FindAllStringSubmatch(msg, -1) {
		if !strings.HasSuffix(m[1], ".com") {
			return m[1]
		}
	}
	return ""
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Code, e.Msg) }

// IsNotFound tells if err is an HTTP 404.
func IsNotFound(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Code == http.StatusNotFound
}

// IsNoLocation tells if err names a region that does not exist. Google
// answers "is not a valid location" (Cloud Tasks), or a 403 "Permission
// denied on 'locations/REGION' (or it may not exist)".
func IsNoLocation(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && (strings.Contains(he.Msg, "not a valid location") ||
		strings.Contains(he.Msg, "'locations/") && strings.Contains(he.Msg, "may not exist"))
}

// IsDenied tells if err is an HTTP 403.
func IsDenied(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Code == http.StatusForbidden
}

// IsProjectNotReady tells if err is the HTTP 403 USER_PROJECT_DENIED:
// "Caller does not have required permission to use project". Right
// after "gcloud projects create", Google Cloud gives this error for 1 to
// 2 minutes (measured on 2026-11-26 and 2026-12-12). A caller without
// the permission serviceusage.services.use gets the same error.
func IsProjectNotReady(err error) bool {
	var he *HTTPError
	if !errors.As(err, &he) || he.Code != http.StatusForbidden {
		return false
	}
	return he.Reason == "USER_PROJECT_DENIED" ||
		strings.Contains(he.Msg, "required permission to use project") ||
		strings.Contains(he.Msg, "serviceusage.services.use")
}

// The API roots.
const (
	computeAPI   = "https://compute.googleapis.com/compute/v1/"
	runAPI       = "https://run.googleapis.com/v2/"
	usageAPI     = "https://serviceusage.googleapis.com/v1/"
	iamAPI       = "https://iam.googleapis.com/v1/"
	crmAPI       = "https://cloudresourcemanager.googleapis.com/v1/"
	tasksAPI     = "https://cloudtasks.googleapis.com/v2/"
	secretsAPI   = "https://secretmanager.googleapis.com/v1/"
	storageAPI   = "https://storage.googleapis.com/storage/v1/"
	schedulerAPI = "https://cloudscheduler.googleapis.com/v1/"
	loggingAPI   = "https://logging.googleapis.com/v2/"
)

// HTTPAPI calls Google APIs with Application Default Credentials, or with
// a `gcloud auth print-access-token` token when ADC is not set up.
type HTTPAPI struct {
	Client       *http.Client
	Token        string // static token (gcloud); empty with ADC
	QuotaProject string

	logs  logPace   // the entries:list calls
	pages pageSlots // the pages of events in memory
	// readers is the most calls at the same time of one read of events; 0:
	// eventReaders. The CLI has more.
	readers int
}

const cloudPlatform = "https://www.googleapis.com/auth/cloud-platform"

// NewHTTPAPI makes the client of the CLI. quotaProject is billed for the API
// calls: user credentials need it. The controller uses NewControllerAPI.
func NewHTTPAPI(ctx context.Context, quotaProject string) (*HTTPAPI, error) {
	opts := []option.ClientOption{option.WithScopes(cloudPlatform)}
	if quotaProject != "" {
		opts = append(opts, option.WithQuotaProject(quotaProject))
	}
	hc, err := gclient.New(ctx, 60*time.Second, opts...)
	if err == nil {
		return &HTTPAPI{Client: hc, QuotaProject: quotaProject, readers: cliEventReaders, pages: pageSlots{n: cliEventPages}, logs: logPace{bulk: cliCallsBulk}}, nil
	}
	token, gerr := gcloudToken(ctx)
	if gerr != nil {
		return nil, fmt.Errorf("no Google credentials (ADC: %v; gcloud: %v). Fix: gcloud auth application-default login", err, gerr)
	}
	return &HTTPAPI{Client: gclient.NoRedirect(&http.Client{Timeout: 60 * time.Second}), Token: token, QuotaProject: quotaProject, readers: cliEventReaders, pages: pageSlots{n: cliEventPages}, logs: logPace{bulk: cliCallsBulk}}, nil
}

// NewControllerAPI makes the client of the controller itself. A service
// account gets no quota project: Google uses the project of the account
// (https://docs.cloud.google.com/docs/quotas/quota-project). The header
// X-Goog-User-Project would need the permission
// serviceusage.services.use, which the controller does not have, and Cloud
// Storage refused each read with it. Only user credentials (a local run)
// need the header.
func NewControllerAPI(ctx context.Context, project string) (*HTTPAPI, error) {
	creds, err := google.FindDefaultCredentials(ctx, cloudPlatform)
	if err == nil && !bytes.Contains(creds.JSON, []byte(`"authorized_user"`)) {
		project = ""
	}
	a, err := NewHTTPAPI(ctx, project)
	if err != nil {
		return nil, err
	}
	a.readers, a.pages.n, a.logs.bulk = 0, 0, 0 // eventReaders: the memory of the controller
	return a, nil
}

// gcloud is the last token of gcloud. A command makes more than one client,
// and gcloud needs 1 to 6 s for each token. The token stays in memory only,
// and only for a short time: "jobvm mcp" runs for hours.
var gcloud struct {
	sync.Mutex
	from  string // the program and its configuration folder
	token string
	at    time.Time
}

const gcloudKeep = 5 * time.Minute

func gcloudToken(ctx context.Context) (string, error) {
	gcloud.Lock()
	defer gcloud.Unlock()
	bin, err := exec.LookPath("gcloud")
	if err != nil {
		return "", err
	}
	from := bin + "\n" + os.Getenv("CLOUDSDK_CONFIG") + "\n" + os.Getenv("HOME")
	if gcloud.from == from && time.Since(gcloud.at) < gcloudKeep {
		return gcloud.token, nil
	}
	progress.Say(ctx, "waits for gcloud (a Google token)")
	start := time.Now()
	out, err := exec.CommandContext(ctx, bin, "auth", "print-access-token").Output()
	if err != nil {
		return "", err
	}
	noteSlowGcloud(ctx, time.Since(start))
	gcloud.from, gcloud.token, gcloud.at = from, strings.TrimSpace(string(out)), time.Now()
	return gcloud.token, nil
}

// noteSlowGcloud tells a person at a terminal how to not wait for gcloud:
// with Application Default Credentials, the CLI does not start it.
func noteSlowGcloud(ctx context.Context, took time.Duration) {
	if took >= 2*time.Second {
		progress.NoteOnce(ctx, "gcloud", fmt.Sprintf("Note: gcloud took %d s to give a token. Faster: gcloud auth application-default login", int(took.Seconds())))
	}
}

// Get implements API.
func (a *HTTPAPI) Get(ctx context.Context, url string, out any) error {
	return a.do(ctx, http.MethodGet, url, nil, out)
}

// Post implements API.
func (a *HTTPAPI) Post(ctx context.Context, url string, in, out any) error {
	return a.do(ctx, http.MethodPost, url, in, out)
}

// Patch implements Patcher. Only "jobvm quota request" uses it, after the
// user agrees.
func (a *HTTPAPI) Patch(ctx context.Context, url string, in, out any) error {
	return a.do(ctx, http.MethodPatch, url, in, out)
}

func (a *HTTPAPI) do(ctx context.Context, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	if url == loggingAPI+"entries:list" {
		if err := a.logs.take(ctx); err != nil {
			return err
		}
		free, err := a.pages.take(ctx)
		if err != nil {
			return err
		}
		defer free()
		// Without the spaces of the pretty print, a page of job.timeline
		// lines has 6.5 MB and not 17.5 MB (2026-12-22).
		url += "?prettyPrint=false"
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
		if a.QuotaProject != "" {
			req.Header.Set("X-Goog-User-Project", a.QuotaProject)
		}
	}
	progress.Say(ctx, doing(req.URL.Host))
	resp, err := a.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer := io.LimitReader(resp.Body, 32<<20)
	if p, ok := out.(*eventPage); ok && a.readers > 0 && resp.StatusCode/100 == 2 {
		if err := p.decode(json.NewDecoder(answer)); err != nil {
			return fmt.Errorf("read the answer: %w", err)
		}
		_, _ = io.Copy(io.Discard, answer) // the connection can then be used again
		return nil
	}
	data, err := io.ReadAll(answer)
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
				Details []struct {
					Reason   string            `json:"reason"`
					Metadata map[string]string `json:"metadata"`
				} `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Error.Message
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		// Cloud Storage puts HTML entities (&#39;) in the message.
		msg = html.UnescapeString(msg)
		reason, perm := "", ""
		for _, d := range e.Error.Details {
			if d.Reason != "" {
				reason, perm = d.Reason, d.Metadata["permission"]
				break
			}
		}
		if perm == "" && resp.StatusCode == http.StatusForbidden {
			perm = deniedPermission(msg)
		}
		return &HTTPError{Code: resp.StatusCode, Msg: firstLine(msg), Reason: reason, Permission: perm}
	}
	if err != nil {
		// The time limit can end in the middle of an answer. The JSON error
		// of the first half would hide it.
		return fmt.Errorf("read the answer: %w", err)
	}
	if out == nil {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(data)
		return nil
	}
	return json.Unmarshal(data, out)
}

// doing is the progress text for a call to a Google API host.
func doing(host string) string {
	service, _, _ := strings.Cut(host, ".")
	if n, ok := map[string]string{
		"bigquery": "BigQuery", "cloudquotas": "Cloud Quotas", "cloudtasks": "Cloud Tasks",
		"compute": "Compute Engine", "logging": "Cloud Logging", "run": "Cloud Run",
		"secretmanager": "Secret Manager", "storage": "Cloud Storage",
	}[service]; ok {
		return "waits for " + n
	}
	return "waits for Google Cloud"
}

// firstLine returns the first line of an error message, cut between two
// words.
func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return textcut.Words(strings.TrimSpace(s), 300, "...")
}
