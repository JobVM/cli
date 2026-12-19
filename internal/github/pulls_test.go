// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPullRequestClientMethods(t *testing.T) {
	orig := "name: ci\non: [push]\n"
	enc := base64.StdEncoding.EncodeToString([]byte(orig))
	// GitHub wraps base64 lines with newlines.
	wrapped := enc[:8] + "\n" + enc[8:] + "\n"

	var createdRef map[string]string
	var updatedFile map[string]string
	var createdPR map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/git/ref/heads/main":
			io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base111"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/git/ref/heads/prefix":
			io.WriteString(w, `{"ref":"refs/heads/prefix-other","object":{"sha":"zzz"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/git/refs":
			_ = json.NewDecoder(r.Body).Decode(&createdRef)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"ref":"refs/heads/jobvm-optimizer/f-0123456789ab"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/contents/.github/workflows/ci.yml" && r.URL.Query().Get("ref") == "base111":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "file", "encoding": "base64", "size": len(orig),
				"path": ".github/workflows/ci.yml", "sha": "blob222", "content": wrapped,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/contents/.github/workflows/dir.yml":
			io.WriteString(w, `{"type":"dir"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/contents/.github/workflows/big.yml":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "file", "encoding": "base64", "size": 500, "sha": "b", "content": enc,
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/app/contents/.github/workflows/ci.yml":
			_ = json.NewDecoder(r.Body).Decode(&updatedFile)
			io.WriteString(w, `{"commit":{"sha":"commit333"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/pulls":
			_ = json.NewDecoder(r.Body).Decode(&createdPR)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"number":14,"html_url":"https://github.com/acme/app/pull/14","state":"open","draft":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	tgt := Target{Owner: "acme", Repo: "app", InstallationID: 7}
	ctx := context.Background()

	sha, err := c.RefSHA(ctx, tgt, "heads/main")
	if err != nil || sha != "base111" {
		t.Fatalf("RefSHA: %q %v", sha, err)
	}
	if _, err := c.RefSHA(ctx, tgt, "heads/prefix"); err == nil {
		t.Error("prefix ref passed")
	}

	if err := c.CreateBranch(ctx, tgt, "jobvm-optimizer/f-0123456789ab", "base111"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	if createdRef["ref"] != "refs/heads/jobvm-optimizer/f-0123456789ab" || createdRef["sha"] != "base111" {
		t.Errorf("createdRef %v", createdRef)
	}

	fc, err := c.Content(ctx, tgt, ".github/workflows/ci.yml", "base111", 1024)
	if err != nil || fc.SHA != "blob222" || fc.Text != orig || fc.Size != len(orig) {
		t.Fatalf("Content: %+v %v", fc, err)
	}
	if _, err := c.Content(ctx, tgt, ".github/workflows/dir.yml", "base111", 1024); err == nil {
		t.Error("dir passed as file")
	}
	if _, err := c.Content(ctx, tgt, ".github/workflows/big.yml", "base111", 100); err == nil {
		t.Error("oversized file passed")
	}
	if _, err := c.UpdateFile(ctx, tgt, ".github/workflows/ci.yml", UpdateFileRequest{Content: "x"}); err == nil {
		t.Error("UpdateFile without sha passed")
	}

	next := "name: ci\non: [push, workflow_dispatch]\n"
	csha, err := c.UpdateFile(ctx, tgt, ".github/workflows/ci.yml", UpdateFileRequest{
		Message: "chore(ci): update label", Content: next, SHA: "blob222", Branch: "jobvm-optimizer/f-0123456789ab",
	})
	if err != nil || csha != "commit333" {
		t.Fatalf("UpdateFile: %q %v", csha, err)
	}
	dec, err := base64.StdEncoding.DecodeString(updatedFile["content"])
	if err != nil || string(dec) != next || updatedFile["sha"] != "blob222" || updatedFile["branch"] != "jobvm-optimizer/f-0123456789ab" {
		t.Errorf("updatedFile %v (%q)", updatedFile, dec)
	}

	pr, err := c.CreatePull(ctx, tgt, CreatePullRequest{
		Title: "chore(ci): update label", Body: "details", Head: "jobvm-optimizer/f-0123456789ab", Base: "main", Draft: true,
	})
	if err != nil || pr.Number != 14 || !pr.Draft || !strings.HasSuffix(pr.HTMLURL, "/pull/14") {
		t.Fatalf("CreatePull: %+v %v", pr, err)
	}
	if createdPR["draft"] != true || createdPR["head"] != "jobvm-optimizer/f-0123456789ab" || createdPR["base"] != "main" {
		t.Errorf("createdPR %v", createdPR)
	}
}
