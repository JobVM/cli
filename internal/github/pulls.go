// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// FileContent is one file returned by Content (GET
// /repos/OWNER/REPO/contents/PATH?ref=REF).
type FileContent struct {
	Path string
	SHA  string
	Size int
	Text string
}

// UpdateFileRequest updates an existing file on a branch.
type UpdateFileRequest struct {
	Message string
	Content string
	SHA     string
	Branch  string
}

// CreatePullRequest opens a pull request in a repository.
type CreatePullRequest struct {
	Title string
	Body  string
	Head  string
	Base  string
	Draft bool
}

// PullRequest is the created pull request returned by CreatePull.
type PullRequest struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
}

// RefSHA returns the object SHA of a git ref, for example "heads/main".
func (c *Client) RefSHA(ctx context.Context, t Target, ref string) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/git/ref/%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo), escapeSegments(ref))
	var out struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	if out.Ref != "refs/"+ref || out.Object.SHA == "" {
		return "", fmt.Errorf("github: ref %q: unexpected answer (ref %q)", ref, out.Ref)
	}
	return out.Object.SHA, nil
}

// CreateBranch creates refs/heads/<branch> pointing to sha (needs
// "contents: write").
func (c *Client) CreateBranch(ctx context.Context, t Target, branch, sha string) error {
	path := fmt.Sprintf("/repos/%s/%s/git/refs", url.PathEscape(t.Owner), url.PathEscape(t.Repo))
	body := map[string]string{"ref": "refs/heads/" + branch, "sha": sha}
	return c.do(ctx, t.InstallationID, http.MethodPost, path, body, nil)
}

// Content reads a regular file at ref through the REST contents API and
// returns its blob SHA and decoded text. maxBytes limits the decoded
// size (0: no extra limit beyond the client body limit).
func (c *Client) Content(ctx context.Context, t Target, filePath, ref string, maxBytes int) (*FileContent, error) {
	path := fmt.Sprintf("/repos/%s/%s/contents/%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo), escapeSegments(filePath))
	if ref != "" {
		path += "?ref=" + url.QueryEscape(ref)
	}
	var out struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Size     int    `json:"size"`
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Content  string `json:"content"`
	}
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if out.Type != "file" {
		return nil, fmt.Errorf("github: %s: expected file, got %q", filePath, out.Type)
	}
	if maxBytes > 0 && out.Size > maxBytes {
		return nil, fmt.Errorf("github: %s: larger than %d bytes", filePath, maxBytes)
	}
	if out.Encoding != "base64" {
		return nil, fmt.Errorf("github: %s: unsupported encoding %q", filePath, out.Encoding)
	}
	if out.SHA == "" {
		return nil, fmt.Errorf("github: %s: empty blob sha", filePath)
	}
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, out.Content)
	raw, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("github: %s: decode content: %w", filePath, err)
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		return nil, fmt.Errorf("github: %s: larger than %d bytes", filePath, maxBytes)
	}
	return &FileContent{Path: out.Path, SHA: out.SHA, Size: len(raw), Text: string(raw)}, nil
}

// UpdateFile commits a replacement for an existing file on req.Branch
// and returns the new commit SHA (needs "contents: write").
func (c *Client) UpdateFile(ctx context.Context, t Target, filePath string, req UpdateFileRequest) (string, error) {
	if req.SHA == "" {
		return "", errors.New("github: UpdateFile requires the current blob sha")
	}
	path := fmt.Sprintf("/repos/%s/%s/contents/%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo), escapeSegments(filePath))
	body := map[string]string{
		"message": req.Message,
		"content": base64.StdEncoding.EncodeToString([]byte(req.Content)),
		"sha":     req.SHA,
		"branch":  req.Branch,
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := c.do(ctx, t.InstallationID, http.MethodPut, path, body, &out); err != nil {
		return "", err
	}
	return out.Commit.SHA, nil
}

// CreatePull opens a pull request and returns its number and URL (needs
// "pull_requests: write").
func (c *Client) CreatePull(ctx context.Context, t Target, req CreatePullRequest) (*PullRequest, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(t.Owner), url.PathEscape(t.Repo))
	body := map[string]any{
		"title": req.Title,
		"body":  req.Body,
		"head":  req.Head,
		"base":  req.Base,
		"draft": req.Draft,
	}
	var out PullRequest
	if err := c.do(ctx, t.InstallationID, http.MethodPost, path, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
