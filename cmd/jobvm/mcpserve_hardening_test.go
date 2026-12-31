// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestCanonicalID(t *testing.T) {
	a, ok1 := canonicalID(json.RawMessage(`"a"`))
	b, ok2 := canonicalID(json.RawMessage(`"\u0061"`))
	if !ok1 || !ok2 || a != b {
		t.Fatalf("expected equivalent string IDs: (%q,%v) vs (%q,%v)", a, ok1, b, ok2)
	}
	z1, ok3 := canonicalID(json.RawMessage(`0`))
	z2, ok4 := canonicalID(json.RawMessage(`-0`))
	if !ok3 || !ok4 || z1 != z2 {
		t.Fatalf("expected equivalent numeric IDs: (%q,%v) vs (%q,%v)", z1, ok3, z2, ok4)
	}
	for _, raw := range []string{`null`, `1.5`, `{}`, `[]`, `true`} {
		if _, ok := canonicalID(json.RawMessage(raw)); ok {
			t.Errorf("canonicalID(%s) = ok, want false", raw)
		}
	}
}

func TestServeInvalidRequests(t *testing.T) {
	input := strings.Join([]string{
		`null`,
		`[]`,
		`123`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		`{"jsonrpc":"1.0","method":"notifications/cancelled"}`,
		`{bad`,
	}, "\n") + "\n"
	var out bytes.Buffer
	s := &mcpServer{Scope: "read", Version: "test"}
	if err := s.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	want := []int{
		rpcInvalidRequest,
		rpcInvalidRequest,
		rpcInvalidRequest,
		rpcInvalidRequest,
		rpcInvalidRequest,
		rpcParse,
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(want) {
		t.Fatalf("got %d responses (%q), want %d", len(lines), out.String(), len(want))
	}
	for i, line := range lines {
		var resp struct {
			Error *rpcErr `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("line %d: invalid json %q: %v", i, line, err)
		}
		if resp.Error == nil || resp.Error.Code != want[i] {
			t.Errorf("line %d: error=%+v, want code %d", i, resp.Error, want[i])
		}
	}
}

func TestStrictJSONRejectsTrailingData(t *testing.T) {
	var in struct {
		Stage string `json:"stage"`
	}
	for _, raw := range []string{`{"stage":"all"} {}`, `{"stage":"all"} 1`, `{"stage":"all"} "x"`} {
		if err := strictJSON(json.RawMessage(raw), &in); err == nil {
			t.Errorf("strictJSON(%s) = nil, want error", raw)
		}
	}
	if err := strictJSON(json.RawMessage(`{"stage":"all"}`), &in); err != nil {
		t.Errorf("strictJSON valid: %v", err)
	}
}

func TestConsoleAPIRefusesHTTPSDowngrade(t *testing.T) {
	c := consoleHTTPClient()
	httpsReq := &http.Request{URL: &url.URL{Scheme: "https", Host: "console.example"}}
	httpReq := &http.Request{URL: &url.URL{Scheme: "http", Host: "console.example"}}
	if err := c.CheckRedirect(httpReq, []*http.Request{httpsReq}); err == nil {
		t.Fatal("expected error on https -> http redirect")
	}
	localReq := &http.Request{URL: &url.URL{Scheme: "http", Host: "127.0.0.1:8080"}}
	if err := c.CheckRedirect(localReq, []*http.Request{httpsReq}); err == nil {
		t.Fatal("expected error on https -> http://127.0.0.1 redirect")
	}
	nextHTTPS := &http.Request{URL: &url.URL{Scheme: "https", Host: "other.example"}}
	if err := c.CheckRedirect(nextHTTPS, []*http.Request{httpsReq}); err != nil {
		t.Fatalf("expected https -> https redirect allowed, got %v", err)
	}
}
