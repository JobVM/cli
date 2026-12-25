// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gclient

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoRedirect(t *testing.T) {
	other := 0
	dst := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other++ }))
	defer dst.Close()
	src := httptest.NewServer(http.RedirectHandler(dst.URL, http.StatusTemporaryRedirect))
	defer src.Close()
	in := src.Client()
	resp, err := NoRedirect(in).Post(src.URL, "text/plain", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || other != 0 {
		t.Errorf("status %d, calls to the other host %d", resp.StatusCode, other)
	}
	if in.CheckRedirect != nil {
		t.Error("NoRedirect changed the client of the caller")
	}
}
