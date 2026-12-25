// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// CheckRun is a completed check run on a commit. JobVM posts one when it
// cannot get a runner for a job (server/provisionfail.go). It needs the
// App permission "checks: write"; without it GitHub answers 403.
type CheckRun struct {
	Name       string
	HeadSHA    string
	DetailsURL string // the job URL; empty: none
	Conclusion string // failure, neutral, ...
	Title      string
	Summary    string // Markdown, at most 65535 characters
	At         time.Time
}

// body is the JSON body of a completed check run.
func (cr CheckRun) body() map[string]any {
	body := map[string]any{
		"name":         cr.Name,
		"status":       "completed",
		"conclusion":   cr.Conclusion,
		"completed_at": cr.At.UTC().Format(time.RFC3339),
		"output":       map[string]string{"title": cr.Title, "summary": cr.Summary},
	}
	if cr.DetailsURL != "" {
		body["details_url"] = cr.DetailsURL
	}
	return body
}

// UpdateCheckRun writes a completed check run again (a new title, text or
// conclusion). HeadSHA is not used: a check run keeps its commit.
func (c *Client) UpdateCheckRun(ctx context.Context, t Target, id int64, cr CheckRun) error {
	path := fmt.Sprintf("/repos/%s/%s/check-runs/%d", url.PathEscape(t.Owner), url.PathEscape(t.Repo), id)
	return c.do(ctx, t.InstallationID, http.MethodPatch, path, cr.body(), nil)
}

// CreateCheckRun posts a completed check run and returns its ID.
func (c *Client) CreateCheckRun(ctx context.Context, t Target, cr CheckRun) (int64, error) {
	body := cr.body()
	body["head_sha"] = cr.HeadSHA
	var out struct {
		ID int64 `json:"id"`
	}
	path := fmt.Sprintf("/repos/%s/%s/check-runs", url.PathEscape(t.Owner), url.PathEscape(t.Repo))
	if err := c.do(ctx, t.InstallationID, http.MethodPost, path, body, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// Annotation is one annotation of a check run. The check run of an
// Actions job has the ID of the job.
type Annotation struct {
	Level   string `json:"annotation_level"` // notice, warning or failure
	Message string `json:"message"`
}

// CheckRunAnnotations returns the first 100 annotations of a check run
// with one call (needs "checks: read"). The server reads the annotations
// of the cancelled jobs of a run attempt (server/rerunfailfast.go).
func (c *Client) CheckRunAnnotations(ctx context.Context, t Target, checkRunID int64) ([]Annotation, error) {
	var out []Annotation
	path := fmt.Sprintf("/repos/%s/%s/check-runs/%d/annotations?per_page=100",
		url.PathEscape(t.Owner), url.PathEscape(t.Repo), checkRunID)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
