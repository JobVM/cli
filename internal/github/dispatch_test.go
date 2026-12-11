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

func TestDispatchWorkflow(t *testing.T) {
	var path, auth string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.Method+" "+r.URL.EscapedPath(), r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	err := c.DispatchWorkflow(context.Background(), Target{Owner: "acme", Repo: "canary"}, "jobvm-canary.yml", "main",
		map[string]string{"label": "jobvm/cpu=2", "canary_id": "jc-1"})
	if err != nil {
		t.Fatal(err)
	}
	if path != "POST /repos/acme/canary/actions/workflows/jobvm-canary.yml/dispatches" || auth != "Bearer tok" {
		t.Errorf("request %s %s", path, auth)
	}
	in, _ := body["inputs"].(map[string]any)
	if body["ref"] != "main" || in["label"] != "jobvm/cpu=2" || in["canary_id"] != "jc-1" {
		t.Errorf("body %v", body)
	}
}
