// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package gclient makes the HTTP clients that send a Google token.
package gclient

import (
	"context"
	"net/http"
	"time"

	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"
)

// New makes a client with Application Default Credentials that does not follow
// a redirect. A timeout of 0 means no limit.
func New(ctx context.Context, timeout time.Duration, opts ...option.ClientOption) (*http.Client, error) {
	hc, _, err := htransport.NewClient(ctx, opts...)
	if err != nil {
		return nil, err
	}
	hc.Timeout = timeout
	return NoRedirect(hc), nil
}

// NoRedirect returns a copy of hc that does not follow a redirect: the caller
// gets the 3xx answer, which is an error. The transport of an authorized
// client adds the token to each request, also to a request that a redirect
// sends to a different host, and a 307 or 308 sends the body there too.
func NoRedirect(hc *http.Client) *http.Client {
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}
