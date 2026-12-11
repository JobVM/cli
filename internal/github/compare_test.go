// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		switch {
		case strings.Contains(r.URL.Path, "/private/"):
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
		case strings.Contains(r.URL.Path, "/big/"):
			io.WriteString(w, `{"files":[{"filename":"a","patch":"`+strings.Repeat("x", compareBodyLimit)+`"}]}`)
		default:
			io.WriteString(w, `{"status":"ahead","ahead_by":2,"total_commits":2,"commits":[{}],
				"files":[{"filename":"docs/a.md","status":"modified","additions":3,"deletions":1,"patch":"@@"},
				{"filename":"b.go","previous_filename":"c.go","status":"renamed"}]}`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t")}
	cmp, err := c.Compare(context.Background(), Target{Owner: "o", Repo: "r"}, "main", "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	if cmp.TotalCommits != 2 || len(cmp.Files) != 2 || cmp.Files[0].Additions != 3 || cmp.Files[1].PreviousFilename != "c.go" {
		t.Errorf("%+v", cmp)
	}
	if want := "/repos/o/r/compare/main...feature/x?per_page=1"; got[0] != want {
		t.Errorf("path %v", got)
	}
	if _, err := c.Compare(context.Background(), Target{Owner: "o", Repo: "private"}, "a", "b"); !errors.Is(err, ErrNoAccess) {
		t.Errorf("403: %v", err)
	}
	if _, err := c.Compare(context.Background(), Target{Owner: "o", Repo: "big"}, "a", "b"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("large: %v", err)
	}
	if _, err := c.Compare(context.Background(), Target{Owner: "o", Repo: "r"}, "a..b", "c"); err == nil {
		t.Error("a bad range was sent")
	}
}
