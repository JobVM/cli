// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// Repository files for the repository configuration (internal/repoconfig).
//
// One GraphQL call reads all the paths at one ref. The REST contents API
// needs one call for each path: two calls when a repository has
// .github/runs-on.yml and no .github/jobvm.yml. The installation token
// needs the App permission "Contents: read" (docs/repo-config.md).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ErrNoAccess tells that the App cannot read the repository files: the
// App has no "Contents: read" permission, the repository is not in the
// installation, or the repository does not exist.
var ErrNoAccess = errors.New("github: no access to the repository contents")

// Blob is one file from Files.
type Blob struct {
	Size      int    // the size in bytes
	Binary    bool   // GitHub found binary data; Text is empty
	Truncated bool   // GitHub did not send all of the text
	Text      string // the file text
}

// Files returns the files at ref ("HEAD", a branch or a commit SHA) that
// exist, by path. A path that does not exist is not in the map. The error
// wraps ErrNoAccess when the App cannot read the repository contents.
func (c *Client) Files(ctx context.Context, owner, repo string, inst int64, ref string, paths []string) (map[string]Blob, error) {
	if len(paths) == 0 {
		return map[string]Blob{}, nil
	}
	var q strings.Builder
	vars := map[string]any{"owner": owner, "name": repo}
	q.WriteString("query($owner: String!, $name: String!")
	for i := range paths {
		fmt.Fprintf(&q, ", $e%d: String!", i)
		vars[fmt.Sprintf("e%d", i)] = ref + ":" + paths[i]
	}
	q.WriteString(") { repository(owner: $owner, name: $name) {")
	for i := range paths {
		fmt.Fprintf(&q, " f%d: object(expression: $e%d) { ... on Blob { byteSize isBinary isTruncated text } }", i, i)
	}
	q.WriteString(" } }")
	type blob struct {
		ByteSize    int    `json:"byteSize"`
		IsBinary    bool   `json:"isBinary"`
		IsTruncated bool   `json:"isTruncated"`
		Text        string `json:"text"`
	}
	var out struct {
		Data struct {
			Repository map[string]*blob `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	err := c.do(ctx, inst, http.MethodPost, c.graphqlPath(owner), map[string]any{"query": q.String(), "variables": vars}, &out)
	switch {
	case err == nil:
	case IsRateLimited(err):
		return nil, err
	case IsStatus(err, http.StatusUnauthorized), IsStatus(err, http.StatusForbidden), IsStatus(err, http.StatusNotFound):
		return nil, fmt.Errorf("%w: %s/%s: %v", ErrNoAccess, owner, repo, err)
	default:
		return nil, err
	}
	for _, e := range out.Errors {
		switch {
		case e.Type == "NOT_FOUND", e.Type == "FORBIDDEN", strings.Contains(e.Message, "not accessible by integration"):
			return nil, fmt.Errorf("%w: %s/%s: %s", ErrNoAccess, owner, repo, e.Message)
		}
	}
	if len(out.Errors) > 0 {
		return nil, fmt.Errorf("github: graphql: %s/%s: %s", owner, repo, out.Errors[0].Message)
	}
	if out.Data.Repository == nil {
		return nil, fmt.Errorf("%w: %s/%s: no repository in the answer", ErrNoAccess, owner, repo)
	}
	files := map[string]Blob{}
	for i, p := range paths {
		b := out.Data.Repository[fmt.Sprintf("f%d", i)]
		if b == nil {
			continue // no file, or a tree (a folder) at this path
		}
		files[p] = Blob{Size: b.ByteSize, Binary: b.IsBinary, Truncated: b.IsTruncated, Text: b.Text}
	}
	return files, nil
}

// graphqlPath returns the GraphQL endpoint. GitHub Enterprise Server has
// the REST API at /api/v3 and GraphQL at /api/graphql. The owner goes in
// the URL fragment: a credential pool reads it (ownerOf) to pick the App
// of the owner, and the HTTP client does not send a fragment.
func (c *Client) graphqlPath(owner string) string {
	frag := "#owner=" + url.PathEscape(owner)
	if base := strings.TrimRight(c.BaseURL, "/"); strings.HasSuffix(base, "/api/v3") {
		return strings.TrimSuffix(base, "/v3") + "/graphql" + frag
	}
	return "/graphql" + frag
}
