// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
)

// TestMCPExcludeIgnoresCase: --exclude also covers a repository name with
// other letters, because GitHub names do not have a letter case.
func TestMCPExcludeIgnoresCase(t *testing.T) {
	g := &mcpGuard{API: &consoleAPI{}, Scope: optimizewire.ScopeRead, Exclude: []string{"acme/Secret"}}
	if !g.excluded("ACME/secret") || g.excluded("acme/web") || g.excluded("") {
		t.Error("excluded: the letter case has an effect")
	}
	old := mcpDoctorCmd
	t.Cleanup(func() { mcpDoctorCmd = old })
	var line string
	mcpDoctorCmd = func(_ context.Context, a []string, out io.Writer) (int, error) {
		line = strings.Join(a, " ")
		io.WriteString(out, "{}")
		return 0, nil
	}
	if _, err := doctorViaCLI(common{repos: multi{"acme/secret", "acme/web"}}, g.Exclude)(context.Background(), "github", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line, "secret") || !strings.Contains(line, "acme/web") {
		t.Errorf("doctor args %s", line)
	}
}

// TestMCPExactArgs: each tool takes only the exact names of its schema, each
// one time. Two readers of the arguments then see the same repository.
func TestMCPExactArgs(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(500) }))
	defer srv.Close()
	ext := &mcpExt{All: true, Doctor: func(context.Context, string, string) (json.RawMessage, error) { called = true; return nil, io.EOF }}
	g := &mcpGuard{API: &consoleAPI{Base: srv.URL, HTTP: srv.Client()}, Scope: consoleapi.ScopeOperate, Exclude: []string{"acme/hidden"}, Ext: ext}
	n := 0
	for _, x := range append(mcpToolList(consoleapi.ScopeOperate, false), ext.tools()...) {
		props, _ := x.Input["properties"].(map[string]any)
		bad := []string{`{"other":1}`, `[]`, `{} {}`}
		for k := range props {
			n++
			bad = append(bad, fmt.Sprintf(`{%q:"a",%q:"b"}`, k, strings.ToUpper(k[:1])+k[1:]), fmt.Sprintf(`{%q:"a"}`, strings.ToUpper(k)),
				fmt.Sprintf(`{%q:"a",%q:"b"}`, k, k), fmt.Sprintf(`{%q:"a","\u%04x%s":"b"}`, k, k[0], k[1:]))
		}
		for _, args := range bad {
			var te *optimizewire.ToolError
			_, err := g.Call(t.Context(), x.Name, json.RawMessage(args))
			if !errors.As(err, &te) || te.Code != "invalid_argument" && te.Code != "bad_args" || called {
				t.Errorf("%s %s: %v, called %v", x.Name, args, err, called)
			}
			called = false
		}
	}
	if n < 30 {
		t.Errorf("only %d parameters", n)
	}
	// The Kelvin sign is a K for Go, and the names in the patch count too.
	for _, args := range []string{`{"finding_id":"f","patch":{"repo":"acme/hidden","Repo":"acme/web"}}`, `{"patch":{"repo":"acme/web"},"Patch":{"repo":"acme/hidden"}}`,
		`{"ris\u212as":[]}`, `{"patch":{"edits":[{"old":"a","Old":"b"}]}}`} {
		if _, err := g.Call(t.Context(), "propose_change", json.RawMessage(args)); err == nil || !strings.HasPrefix(err.Error(), "invalid_argument") || called {
			t.Errorf("%s: %v", args, err)
		}
	}
	for _, et := range (&eventServer{Exclude: g.Exclude}).types() {
		for _, args := range []string{`{"repo":"acme/web","repo":"acme/hidden"}`, `{"Repo":"acme/hidden"}`} {
			if _, err := et.parse(json.RawMessage(args)); err == nil {
				t.Errorf("event %s: %s", et.Name, args)
			}
		}
	}
}

// TestMCPExcludeJobRows: when the controller gives rows of an excluded
// repository, the guard removes them.
func TestMCPExcludeJobRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"tool":"query_jobs","api_version":"v1","provenance":{"source":"job_facts","repo":"acme/hidden"},"suspicious_content":false,"data":{"jobs":[`+
			`{"job_id":"12345678901234567890","repo":"ACME/hidden","workflow":"private","job_name":"deploy"},{"job_id":"2","repo":"acme/web","workflow":"ci","job_name":"build"}],"truncated":true}}`)
	}))
	defer srv.Close()
	g := &mcpGuard{API: &consoleAPI{Base: srv.URL, HTTP: srv.Client()}, Scope: consoleapi.ScopeRead, Exclude: []string{"acme/hidden"}}
	b, err := g.Call(t.Context(), "query_jobs", json.RawMessage(`{"repo":"acme/web"}`))
	s := string(b)
	if err != nil || strings.Contains(s, "hidden") || strings.Contains(s, "private") || strings.Contains(s, "123456789") || !strings.Contains(s, `"job_name":"build"`) || !strings.Contains(s, `"truncated":true`) {
		t.Errorf("%v\n%s", err, s)
	}
}
