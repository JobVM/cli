// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
)

// A redirect to another host must not get the API token: Go keeps a
// custom header such as PRIVATE-TOKEN on a redirect to any host.
func TestRedirectToOtherHostKeepsToken(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "" {
			leaked.Store(true)
		}
		w.Write([]byte(`{"version":"19.1.0"}`))
	}))
	defer other.Close()
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/version":
			http.Redirect(w, r, other.URL+"/api/v4/version", http.StatusFound)
		case "/api/v4/projects/1":
			http.Redirect(w, r, "/api/v4/projects/2", http.StatusMovedPermanently)
		case "/api/v4/projects/2":
			if r.Header.Get("PRIVATE-TOKEN") != "glpat-secret" {
				http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"id":2,"path_with_namespace":"acme/web"}`))
		}
	}))
	defer gl.Close()
	for _, hc := range []*http.Client{nil, gl.Client()} {
		c := &gitlab.Client{BaseURL: gl.URL, Token: "glpat-secret", HTTP: hc}
		if _, err := c.Version(context.Background()); err == nil {
			t.Error("a redirect to another host: no error")
		}
		if leaked.Load() {
			t.Fatal("the other host got the API token")
		}
		// A redirect on the same host still works, with the token.
		p, err := c.Project(context.Background(), "1")
		if err != nil || p.ID != 2 {
			t.Errorf("a redirect on the same host: %+v, %v", p, err)
		}
	}
}
