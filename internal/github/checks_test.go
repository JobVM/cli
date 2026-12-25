// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCreateCheckRun(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/repos/acme/web/check-runs" {
			t.Errorf("call %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(201)
		w.Write([]byte(`{"id":99}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t")}
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	id, err := c.CreateCheckRun(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 7},
		CheckRun{Name: "JobVM: no runner", HeadSHA: "abc", Conclusion: "failure", Title: "T", Summary: "S", At: at, DetailsURL: "https://x"})
	if err != nil || id != 99 {
		t.Fatalf("id %d err %v", id, err)
	}
	out := got["output"].(map[string]any)
	if got["head_sha"] != "abc" || got["status"] != "completed" || got["conclusion"] != "failure" ||
		got["completed_at"] != "2026-11-24T10:00:00Z" || got["details_url"] != "https://x" || out["title"] != "T" || out["summary"] != "S" {
		t.Errorf("body %v", got)
	}
	// No permission: a 403 that is not a rate limit.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	}))
	defer srv2.Close()
	c.BaseURL = srv2.URL
	_, err = c.CreateCheckRun(context.Background(), Target{Owner: "acme", Repo: "web"}, CheckRun{At: at})
	if !IsStatus(err, 403) || IsRateLimited(err) {
		t.Errorf("err %v", err)
	}
}

func TestInstallationPermissions(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	tokenCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/app/installations/42/access_tokens" {
			t.Errorf("call %s %s", r.Method, r.URL.Path)
		}
		tokenCalls++
		w.WriteHeader(201)
		w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z","permissions":{"checks":"write","metadata":"read"}}`))
	}))
	defer srv.Close()
	app := &App{AppID: 7, Key: key, BaseURL: srv.URL}
	sw := &Swappable{}
	sw.Set(app)
	ctx := context.Background()
	for name, ts := range map[string]TokenSource{"app": app, "swappable": sw, "pool": NewPool(Credential{Name: "a", App: app})} {
		c := &Client{BaseURL: srv.URL, Tokens: ts}
		got, err := c.InstallationPermissions(ctx, 42)
		if err != nil || got["checks"] != "write" || got["metadata"] != "read" {
			t.Errorf("%s: perms %v err %v", name, got, err)
		}
	}
	// The token is in the cache: one token call only.
	if tokenCalls != 1 {
		t.Errorf("token calls %d", tokenCalls)
	}
	// The caller gets a copy of the map.
	got, _ := app.Permissions(ctx, 42)
	got["checks"] = "none"
	if again, _ := app.Permissions(ctx, 42); again["checks"] != "write" {
		t.Errorf("cache changed: %v", again)
	}
	// A token credential: the permissions are not known.
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("pat")}
	if _, err := c.InstallationPermissions(ctx, 42); !errors.Is(err, ErrPermissionsUnknown) {
		t.Errorf("token: err %v", err)
	}
	// An empty Swappable: not known.
	c = &Client{BaseURL: srv.URL, Tokens: &Swappable{}}
	if _, err := c.InstallationPermissions(ctx, 42); !errors.Is(err, ErrPermissionsUnknown) {
		t.Errorf("empty swappable: err %v", err)
	}
}

func TestCheckRunAnnotations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/repos/acme/web/check-runs/42/annotations" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("call %s %s", r.Method, r.URL)
		}
		w.Write([]byte(`[{"path":".github","annotation_level":"failure","message":"The strategy configuration was canceled because \"test._1\" failed"},` +
			`{"path":".github","annotation_level":"failure","message":"The operation was canceled."}]`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t")}
	got, err := c.CheckRunAnnotations(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 7}, 42)
	if err != nil || len(got) != 2 || got[0].Level != "failure" ||
		got[0].Message != `The strategy configuration was canceled because "test._1" failed` {
		t.Fatalf("annotations %+v err %v", got, err)
	}
}

func TestUpdateCheckRun(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/repos/acme/web/check-runs/99" {
			t.Errorf("call %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"id":99}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t")}
	err := c.UpdateCheckRun(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 7}, 99,
		CheckRun{Name: "n", HeadSHA: "abc", Conclusion: "success", Title: "T", Summary: "S"})
	if err != nil {
		t.Fatal(err)
	}
	if _, sha := got["head_sha"]; sha || got["status"] != "completed" || got["conclusion"] != "success" || got["output"].(map[string]any)["title"] != "T" {
		t.Errorf("body %v", got)
	}
}
