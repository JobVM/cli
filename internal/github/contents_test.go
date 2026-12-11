// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFilesOneGraphQLCall(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/graphql" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("request %s %s?%s auth %q", r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"))
		}
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		if body.Variables["owner"] != "acme" || body.Variables["name"] != "app" ||
			body.Variables["e0"] != "abc123:.github/jobvm.yml" || body.Variables["e1"] != "abc123:.github/runs-on.yml" ||
			!strings.Contains(body.Query, "f1: object(expression: $e1) { ... on Blob { byteSize isBinary isTruncated text } }") {
			t.Errorf("body %s", b)
		}
		io.WriteString(w, `{"data":{"repository":{"f0":null,"f1":{"byteSize":12,"isBinary":false,"isTruncated":false,"text":"runners: {}\n"}}}}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	files, err := c.Files(context.Background(), "acme", "app", 7, "abc123", []string{".github/jobvm.yml", ".github/runs-on.yml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[".github/runs-on.yml"].Text != "runners: {}\n" || files[".github/runs-on.yml"].Size != 12 || calls != 1 {
		t.Errorf("files %+v calls %d", files, calls)
	}
}

func TestFilesNoAccess(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		noAcc  bool
	}{
		"no contents permission":  {200, `{"data":{"repository":{"f0":null}},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, true},
		"not in the installation": {200, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository with the name 'acme/app'."}]}`, true},
		"http 403":                {403, `{"message":"Resource not accessible by integration"}`, true},
		"http 401":                {401, `{"message":"Bad credentials"}`, true},
		"server error":            {502, `bad gateway`, false},
		"other graphql error":     {200, `{"errors":[{"type":"INTERNAL","message":"Something went wrong"}]}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
		_, err := c.Files(context.Background(), "acme", "app", 7, "HEAD", []string{".github/runs-on.yml"})
		if err == nil || errors.Is(err, ErrNoAccess) != tc.noAcc {
			t.Errorf("%s: err %v, no access want %v", name, err, tc.noAcc)
		}
		if strings.Contains(err.Error(), "tok") {
			t.Errorf("%s: the error has the token: %v", name, err)
		}
		srv.Close()
	}
}

func TestGraphQLPath(t *testing.T) {
	if p := (&Client{}).graphqlPath("acme"); p != "/graphql#owner=acme" || ownerOf(p) != "acme" {
		t.Errorf("github.com: %q owner %q", p, ownerOf(p))
	}
	c := &Client{BaseURL: "https://ghe.example.com/api/v3/"}
	if p := c.graphqlPath("acme"); p != "https://ghe.example.com/api/graphql#owner=acme" || ownerOf(p) != "acme" {
		t.Errorf("GHES: %q", p)
	}
}
