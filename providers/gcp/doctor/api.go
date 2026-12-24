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
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"

	"github.com/jobvm/cli/internal/progress"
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
}

// NewHTTPAPI makes a client. quotaProject is billed for the API calls.
func NewHTTPAPI(ctx context.Context, quotaProject string) (*HTTPAPI, error) {
	opts := []option.ClientOption{option.WithScopes("https://www.googleapis.com/auth/cloud-platform")}
	if quotaProject != "" {
		opts = append(opts, option.WithQuotaProject(quotaProject))
	}
	hc, _, err := htransport.NewClient(ctx, opts...)
	if err == nil {
		hc.Timeout = 60 * time.Second
		return &HTTPAPI{Client: hc, QuotaProject: quotaProject}, nil
	}
	progress.Say(ctx, "waits for gcloud (a Google token)")
	start := time.Now()
	out, gerr := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token").Output()
	if gerr != nil {
		return nil, fmt.Errorf("no Google credentials (ADC: %v; gcloud: %v). Fix: gcloud auth application-default login", err, gerr)
	}
	noteSlowGcloud(ctx, time.Since(start))
	return &HTTPAPI{Client: &http.Client{Timeout: 60 * time.Second}, Token: strings.TrimSpace(string(out)), QuotaProject: quotaProject}, nil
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
				Details []struct {
					Reason string `json:"reason"`
				} `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Error.Message
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		reason := ""
		for _, d := range e.Error.Details {
			if d.Reason != "" {
				reason = d.Reason
				break
			}
		}
		return &HTTPError{Code: resp.StatusCode, Msg: firstLine(msg), Reason: reason}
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

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
