// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
)

// A server that sends empty pages with X-Next-Page must not keep
// GroupProjects in a loop (finding 10 of the review 2026-11-28).
func TestGroupProjectsPageLimit(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("X-Next-Page", strconv.Itoa(int(n)+1))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
	}))
	defer srv.Close()
	c := &gitlab.Client{BaseURL: srv.URL}
	list, more, err := c.GroupProjects(context.Background(), "acme", 150)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 || !more {
		t.Errorf("list %d, more %v; want 0 and true", len(list), more)
	}
	if n := calls.Load(); n != 150/100+2 {
		t.Errorf("%d page reads, want %d", n, 150/100+2)
	}
}

// ParseConfig refuses http:// for a host that is not loopback: the API
// token goes over the network in clear text (finding 9 of the review
// 2026-11-28). Loopback (the tests) is accepted.
func TestParseConfigScheme(t *testing.T) {
	cases := []struct {
		url string
		ok  bool
	}{
		{"https://gitlab.example.com", true},
		{"http://gitlab.example.com", false},
		{"http://10.0.0.5:8080", false},
		{"http://127.0.0.1:41234", true},
		{"http://[::1]:41234", true},
		{"http://localhost:8080", true},
		{"http://localhost.example.com", false},
		{"ftp://gitlab.example.com", false},
		{"https://", false},
	}
	for _, c := range cases {
		_, err := gitlab.ParseConfig(`{"url":"` + c.url + `","projects":["a/b"]}`)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.url, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "https://") {
			t.Errorf("%s: the error %q does not name https://", c.url, err)
		}
	}
}
