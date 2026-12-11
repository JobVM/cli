// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAccountType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/acme":
			json.NewEncoder(w).Encode(map[string]any{"login": "acme", "type": "Organization"})
		case "/users/bob":
			json.NewEncoder(w).Encode(map[string]any{"login": "bob", "type": "User"})
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	ctx := context.Background()
	if typ, err := c.AccountType(ctx, "acme", 1); err != nil || typ != "Organization" {
		t.Errorf("acme: %q %v", typ, err)
	}
	if typ, err := c.AccountType(ctx, "bob", 1); err != nil || typ != "User" {
		t.Errorf("bob: %q %v", typ, err)
	}
	if _, err := c.AccountType(ctx, "ghost", 1); !IsStatus(err, 404) {
		t.Errorf("ghost: %v", err)
	}
}
