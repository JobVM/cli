// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The compare API for the changed paths of a workflow run (S7,
// internal/runpaths). One call gives the changed files of a commit
// range: GET /repos/{owner}/{repo}/compare/{base}...{head}. GitHub puts
// at most 300 files on the first page. The commits of the range are
// paged: per_page=1 keeps the answer small. The installation token needs
// the App permission "Contents: read" for a private repository.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// CompareMaxFiles is the most files that the compare API sends.
const CompareMaxFiles = 300

// compareBodyLimit is the largest compare answer that the client reads.
// The answer has the patch of each file, so 300 files can be large.
const compareBodyLimit = 16 << 20

// ErrTooLarge tells that the compare answer was larger than the limit.
var ErrTooLarge = errors.New("github: the compare answer is too large")

// CompareFile is one changed file of a commit range.
type CompareFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"` // added, removed, modified, renamed, copied, changed, unchanged
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
}

// Comparison is the part of the compare answer that JobVM reads.
type Comparison struct {
	Status       string        `json:"status"` // ahead, behind, identical, diverged
	AheadBy      int           `json:"ahead_by"`
	BehindBy     int           `json:"behind_by"`
	TotalCommits int           `json:"total_commits"`
	Files        []CompareFile `json:"files"`
}

// escapeRef escapes each part of a ref and keeps the slashes of a
// branch name such as feature/x.
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// Compare returns the changed files of the range base...head (the files
// that changed on head since the merge base). The error wraps ErrNoAccess
// for a 403 answer that is not a rate limit (the App cannot read the
// contents), and ErrTooLarge for an answer over 16 MiB.
func (c *Client) Compare(ctx context.Context, t Target, base, head string) (*Comparison, error) {
	if base == "" || head == "" || strings.Contains(base+head, "..") {
		return nil, fmt.Errorf("github compare: bad range %q...%q", base, head)
	}
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s?per_page=1", url.PathEscape(t.Owner), url.PathEscape(t.Repo),
		escapeRef(base), escapeRef(head))
	cc := *c
	cc.bodyLimit = compareBodyLimit
	cc.onResponse = nil
	var out Comparison
	err := cc.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out)
	var se *json.SyntaxError
	switch {
	case err == nil:
		return &out, nil
	case IsRateLimited(err):
		return nil, err
	case IsStatus(err, http.StatusForbidden), IsStatus(err, http.StatusUnauthorized):
		return nil, fmt.Errorf("%w: %s/%s: %v", ErrNoAccess, t.Owner, t.Repo, err)
	case errors.As(err, &se): // a body cut at the limit
		return nil, fmt.Errorf("%w: %s/%s", ErrTooLarge, t.Owner, t.Repo)
	}
	return nil, err
}
