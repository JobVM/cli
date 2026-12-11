// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A large error body that is not JSON (for example an HTML page of a
// proxy) must not go into APIError.Message whole: the pool keeps the
// last calls with their errors (review L2). The rate-limit check still
// reads the full body.
func TestSendBoundsNonJSONErrorBody(t *testing.T) {
	page := "<html>" + strings.Repeat("x", 100<<10) + "</html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxy":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(page))
		case "/secondary":
			w.Header().Set("X-RateLimit-Remaining", "12")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(page + " You have exceeded a secondary rate limit"))
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Tokens: StaticToken("t")}

	err := c.do(context.Background(), 0, http.MethodGet, "/proxy", nil, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadGateway {
		t.Fatalf("want a 502 APIError, got %.200v", err)
	}
	if n := len(ae.Message); n > 2048 {
		t.Errorf("message has %d bytes, want at most 2048", n)
	}
	if !strings.Contains(ae.Message, "GET /proxy: <html>xxx") {
		t.Errorf("message lost its start: %.80q", ae.Message)
	}

	err = c.do(context.Background(), 0, http.MethodGet, "/secondary", nil, nil)
	if !errors.As(err, &ae) || !ae.RateLimited {
		t.Fatalf("a secondary limit after a long body must stay a rate limit, got %.200v", err)
	}
	if n := len(ae.Message); n > 2048 {
		t.Errorf("message has %d bytes, want at most 2048", n)
	}
}
