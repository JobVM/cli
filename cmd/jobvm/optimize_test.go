// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/rightsize"
)

// fakeConsole is the optimizer tool API of a controller console
// (POST /console/api/optimize/v1/TOOL). It holds two findings, one of
// the repository acme/secret.
type fakeConsole struct {
	mu    sync.Mutex
	recs  map[string]*optimizewire.Record
	calls []string
}

const fakeToken = "console-token-1"

func newFakeConsole(t *testing.T) *fakeConsole {
	t.Helper()
	f := &fakeConsole{recs: map[string]*optimizewire.Record{}}
	for _, r := range []optimizewire.Record{
		{Finding: optimizewire.Finding{ID: "f-0123456789ab", Rule: "rightsize", Kind: "downsize", Title: "A smaller VM",
			Scope:    optimizewire.Scope{Repo: "acme/web", Workflow: "ci", Job: "build"},
			Evidence: []optimizewire.Evidence{{Name: "cpu_p95", Value: 20, Unit: "%"}},
			Saving:   optimizewire.Saving{USD30d: 12.5, Minutes30d: 0, Basis: "measured", Method: "list prices"},
			Change:   optimizewire.Change{Kind: "label", Where: "runs-on", From: "cpu=8", To: "cpu=4"}, Confidence: "high"},
			Status: optimizewire.StatusNew, Active: true},
		{Finding: optimizewire.Finding{ID: "f-ba9876543210", Rule: "flaky", Kind: "flaky", Title: "A flaky job",
			Scope: optimizewire.Scope{Repo: "acme/secret"}, Confidence: "low"}, Status: optimizewire.StatusNew, Active: true},
	} {
		f.recs[r.ID] = &r
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	old := optimizeTarget
	t.Cleanup(func() { optimizeTarget = old })
	optimizeTarget = func(context.Context, common, string) (*consoleAPI, error) {
		return &consoleAPI{Base: srv.URL, Token: fakeToken, HTTP: srv.Client()}, nil
	}
	return f
}

func writeJSONTest(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeConsole) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		writeJSONTest(w, 401, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "no"}})
		return
	}
	tool, ok := strings.CutPrefix(r.URL.Path, "/console/api/optimize/v1/")
	if !ok || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, tool)
	env := func(data any) optimizewire.Envelope {
		return optimizewire.Envelope{Tool: tool, APIVersion: optimizewire.APIVersion, Provenance: optimizewire.Provenance{Source: "findings_store"}, Data: data}
	}
	switch tool {
	case "status":
		var in struct{ ID, Status, Reason string }
		_ = json.Unmarshal(b, &in)
		rec := f.recs[in.ID]
		if rec == nil {
			writeJSONTest(w, 404, map[string]any{"error": map[string]string{"code": "invalid_argument", "message": "optimize: not found"}})
			return
		}
		rec.History = append(rec.History, optimizewire.HistoryItem{At: time.Now(), From: rec.Status, To: in.Status, By: "api", Reason: in.Reason})
		rec.Status = in.Status
		writeJSONTest(w, 200, rec)
	case "list_findings":
		var in struct {
			Status string `json:"status"`
			Limit  int    `json:"limit"`
		}
		_ = json.Unmarshal(b, &in)
		var l optimizewire.FindingList
		for _, id := range []string{"f-0123456789ab", "f-ba9876543210"} {
			if rec := f.recs[id]; in.Status == "" || rec.Status == in.Status {
				l.Total++
				l.Findings = append(l.Findings, *rec)
			}
		}
		e := env(l)
		asOf := time.Date(2026, 11, 27, 9, 30, 0, 0, time.UTC)
		e.Freshness = &optimizewire.Freshness{AsOf: &asOf, Stale: true, Refreshing: true}
		writeJSONTest(w, 200, e)
	case "get_finding":
		var in struct{ ID string }
		_ = json.Unmarshal(b, &in)
		rec := f.recs[in.ID]
		if rec == nil {
			writeJSONTest(w, 404, map[string]any{"error": optimizewire.ToolError{Code: "not_found", Message: "no finding"}})
			return
		}
		writeJSONTest(w, 200, env(optimizewire.FindingDetail{Record: *rec}))
	case "propose_change":
		writeJSONTest(w, 200, env(optimizewire.ProposeResult{Result: "rejected", FailedChecks: []string{"file_not_checked"}}))
	case "open_pr":
		var in struct {
			FindingID  string `json:"finding_id"`
			ProposalID string `json:"proposal_id"`
			Path       string `json:"path"`
		}
		_ = json.Unmarshal(b, &in)
		if in.Path == ".github/workflows/stale.yml" {
			writeJSONTest(w, 200, optimizewire.OpenPRResult{Result: "rejected", FindingID: in.FindingID, FailedChecks: []string{"stale_old_value"}})
			return
		}
		if in.Path == ".github/workflows/existing.yml" {
			writeJSONTest(w, 200, optimizewire.OpenPRResult{
				Result: "already_open", FindingID: in.FindingID,
				PullRequest: &optimizewire.PullRequest{Number: 5, URL: "https://github.com/acme/web/pull/5", Branch: "jobvm-optimizer/" + in.FindingID, Base: "main", Draft: true},
			})
			return
		}
		pid := in.ProposalID
		if pid == "" {
			pid = "p-111111111111"
		}
		writeJSONTest(w, 200, optimizewire.OpenPRResult{
			Result: "opened", FindingID: in.FindingID, ProposalID: pid, Generated: in.ProposalID == "",
			PullRequest: &optimizewire.PullRequest{Number: 12, URL: "https://github.com/acme/web/pull/12", Branch: "jobvm-optimizer/" + in.FindingID, Base: "main", Draft: true},
		})
	default:
		writeJSONTest(w, 404, map[string]any{"error": optimizewire.ToolError{Code: "unknown_tool", Message: "no tool"}})
	}
}

func TestOptimizeCommand(t *testing.T) {
	f := newFakeConsole(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"optimize", "--project", "proj-p1"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{"A smaller VM", "acme/web / ci / build", "cpu=8 -> cpu=4", "new", "2 open findings",
		"the findings are of 2026-11-27 09:30 UTC. The controller runs the rules now"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"optimize", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep struct {
		Total     int                     `json:"total"`
		Freshness *optimizewire.Freshness `json:"freshness"`
		Findings  []optimizewire.Record   `json:"findings"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Findings) != 2 || rep.Total != 2 || rep.Freshness == nil || !rep.Freshness.Refreshing {
		t.Fatalf("json %v: %s", err, out.String())
	}
	id := rep.Findings[0].ID

	out.Reset()
	if code, err := run(context.Background(), []string{"optimize", "dismiss", id, "--project", "proj-p1", "--reason", "a benchmark"}, &out); err != nil || code != 0 {
		t.Fatalf("dismiss: %d %v", code, err)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"optimize", "show", id, "--project", "proj-p1"}, &out); err != nil || code != 0 {
		t.Fatalf("show: %d %v", code, err)
	}
	if s := out.String(); !strings.Contains(s, "dismissed") || !strings.Contains(s, "a benchmark") || !strings.Contains(s, "Evidence") {
		t.Errorf("show:\n%s", s)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"optimize", "--project", "proj-p1", "--status", "dismissed"}, &out); err != nil || code != 0 ||
		!strings.Contains(out.String(), "A smaller VM") || strings.Contains(out.String(), "A flaky job") {
		t.Errorf("status filter: %d %v\n%s", code, err, out.String())
	}
	if code, _ := run(context.Background(), []string{"optimize", "accept", "f-zz", "--project", "proj-p1"}, &out); code == 0 {
		t.Error("a bad id passed")
	}
	if code, err := run(context.Background(), []string{"optimize", "show", "f-000000000000", "--project", "proj-p1"}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "not_found") {
		t.Errorf("unknown finding: %d %v", code, err)
	}
	if code, _ := run(context.Background(), []string{"optimize", "--project", "proj-p1", "--status", "open"}, &out); code != 2 {
		t.Errorf("bad status: %d", code)
	}
	if strings.Join(f.calls, ",") != "list_findings,list_findings,status,get_finding,list_findings,get_finding" {
		t.Errorf("calls %v", f.calls)
	}
}

// The headline, the steps and the jobs of a finding, and the small findings.
func TestOptimizeAdvice(t *testing.T) {
	f := newFakeConsole(t)
	const sig = "0123456789abcdef"
	f.recs["f-ba9876543210"].Finding = optimizewire.Finding{ID: "f-ba9876543210", Rule: "same_error", Kind: "same_error", Title: "old title",
		Scope: optimizewire.Scope{Repo: "acme/web", Key: "error:" + sig}, Evidence: []optimizewire.Evidence{{Name: "jobs", Value: 7}},
		Change: optimizewire.Change{Kind: "none", Text: "Find the cause (error_shape in job_facts)."}, Confidence: "medium"}
	f.recs["f-0123456789ab"].Saving = optimizewire.Saving{USD30d: 0.02, Minutes30d: 1, Basis: "measured"}
	f.recs["f-ba9876543210"].Examples = []string{"4712", "4711"}
	cli := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if code, err := run(t.Context(), append(append([]string{"optimize"}, args...), "--project", "proj-p1"), &out); err != nil || code != 0 {
			t.Fatalf("%v: %d %v", args, code, err)
		}
		return out.String()
	}
	list := cli()
	for _, w := range []string{"7 jobs failed with the same error", "1 small finding: ", "--small", "2 open findings"} {
		if !strings.Contains(list, w) {
			t.Errorf("list: no %q:\n%s", w, list)
		}
	}
	if strings.Contains(list, "f-0123456789ab") || strings.Contains(list, "same_error") {
		t.Errorf("list:\n%s", list)
	}
	if s := cli("--small"); !strings.Contains(s, "f-0123456789ab") || strings.Contains(s, "small finding") {
		t.Errorf("--small:\n%s", s)
	}
	show := cli("show", "f-ba9876543210")
	for _, w := range []string{"7 jobs failed with the same error\nacme/web\n", "What to do:\n  1. Open the failed jobs", "--view failed --days 7 --repo acme/web --error " + sig, "Example jobs: 4712 4711\n", "kind same_error"} {
		if !strings.Contains(show, w) {
			t.Errorf("show: no %q:\n%s", w, show)
		}
	}
}

func TestOptimizeAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler()) // the console is off
	defer srv.Close()
	a := &consoleAPI{Base: srv.URL, Token: "x", HTTP: srv.Client()}
	if _, err := a.Call(context.Background(), "list_findings", map[string]any{}); err == nil || !strings.Contains(err.Error(), "enable_console") {
		t.Errorf("console off: %v", err)
	}
	f := newFakeConsole(t)
	_ = f
	a, _ = optimizeTarget(context.Background(), common{}, "")
	a.Token = "wrong"
	if _, err := a.Call(context.Background(), "list_findings", map[string]any{}); err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("bad token: %v", err)
	}
	for u, ok := range map[string]bool{"https://ctl.example.run.app": true, "http://127.0.0.1:8080": true, "http://localhost:1": true,
		"http://ctl.example.com": false, "ftp://x": false, "nohost": false} {
		if err := checkConsoleURL(u); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func mcpRun(t *testing.T, s *mcpServer, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var msgs []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func TestMCPServer(t *testing.T) {
	newFakeConsole(t)
	a, _ := optimizeTarget(context.Background(), common{}, "")
	s := &mcpServer{Call: (&mcpGuard{API: a, Scope: optimizewire.ScopePropose}).Call, Version: "test"}
	msgs := mcpRun(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_findings","arguments":{"limit":5}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_finding","arguments":{"id":"f-000000000000"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"nope"}`,
		`not json`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"status","arguments":{"id":"f-0123456789ab","status":"fixed"}}}`,
	)
	if len(msgs) != 8 {
		t.Fatalf("want 8 answers, got %d: %v", len(msgs), msgs)
	}
	init := msgs[0]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || init["serverInfo"].(map[string]any)["name"] != "jobvm-optimize" {
		t.Errorf("initialize %v", init)
	}
	tools := msgs[1]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(mcpToolList(optimizewire.ScopePropose, false)) {
		t.Errorf("tools %v", tools)
	}
	res := msgs[2]["result"].(map[string]any)
	sc := res["structuredContent"].(map[string]any)
	if res["isError"] != false || sc["tool"] != "list_findings" || sc["api_version"] != "v1" {
		t.Errorf("call %v", res)
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"api_version":"v1"`) {
		t.Errorf("text %s", text)
	}
	if r := msgs[3]["result"].(map[string]any); r["isError"] != true {
		t.Errorf("tool error %v", r)
	}
	if e := msgs[4]["error"].(map[string]any); e["code"].(float64) != -32601 {
		t.Errorf("unknown method %v", e)
	}
	if e := msgs[5]["error"].(map[string]any); e["code"].(float64) != -32700 {
		t.Errorf("parse error %v", e)
	}
	if msgs[6]["id"].(float64) != 6 {
		t.Errorf("ping %v", msgs[6])
	}
	// "status" is a path of the REST face, not a tool: no status change
	// through MCP.
	if e, ok := msgs[7]["error"].(map[string]any); !ok || e["code"].(float64) != -32602 {
		t.Errorf("status as a tool %v", msgs[7])
	}
	// An unknown protocol version gets the newest version of the server.
	msgs = mcpRun(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	if v := msgs[0]["result"].(map[string]any)["protocolVersion"]; v != mcpVersions[0] {
		t.Errorf("version %v", v)
	}
}

func TestMCPCommand(t *testing.T) {
	f := newFakeConsole(t)
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"mcp", "--print-schema"}, &out); err != nil || code != 0 {
		t.Fatalf("schema: %d %v", code, err)
	}
	var schema struct {
		APIVersion string `json:"api_version"`
		Tools      []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out.Bytes(), &schema); err != nil || schema.APIVersion != "v1" || len(schema.Tools) != len(mcpToolList(consoleapi.ScopeOperate, true))+len((&mcpExt{}).tools()) {
		t.Fatalf("schema %v: %s", err, out.String())
	}
	oldIn := mcpStdin
	t.Cleanup(func() { mcpStdin = oldIn })
	mcpStdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_findings","arguments":{}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"propose_change","arguments":{}}}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_finding","arguments":{"id":"f-ba9876543210"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"query_jobs","arguments":{"repo":"acme/secret"}}}` + "\n")
	out.Reset()
	auditFile := t.TempDir() + "/audit.jsonl"
	if code, err := run(context.Background(), []string{"mcp", "--project", "proj-p1", "--scope", "read", "--exclude", "acme/secret", "--audit", auditFile}, &out); err != nil || code != 0 {
		t.Fatalf("mcp: %d %v", code, err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "rightsize") || strings.Contains(lines[0], "acme/secret") || !strings.Contains(lines[0], `\"total\":1`) {
		t.Errorf("list:\n%s", out.String())
	}
	if len(lines) == 4 && (!strings.Contains(lines[1], `"isError":true`) || !strings.Contains(lines[1], "denied")) {
		t.Errorf("propose with scope read:\n%s", lines[1])
	}
	if len(lines) == 4 && (!strings.Contains(lines[2], `"isError":true`) || !strings.Contains(lines[2], "not_found")) {
		t.Errorf("finding of an excluded repository:\n%s", lines[2])
	}
	if len(lines) == 4 && (!strings.Contains(lines[3], `"isError":true`) || !strings.Contains(lines[3], "excluded")) {
		t.Errorf("jobs of an excluded repository:\n%s", lines[3])
	}
	// The scope and the exclude list stop calls in the CLI: the console
	// got only the list and the get.
	if strings.Join(f.calls, ",") != "list_findings,get_finding" {
		t.Errorf("console calls %v", f.calls)
	}
	b, err := os.ReadFile(auditFile)
	if err != nil || strings.Count(string(b), `"event":"optimizer.tool_call"`) != 4 || !strings.Contains(string(b), `"reason":"denied"`) {
		t.Errorf("audit %v:\n%s", err, b)
	}
	if code, _ := run(context.Background(), []string{"mcp", "--project", "proj-p1", "--scope", "admin"}, &out); code != 2 {
		t.Errorf("bad scope: %d", code)
	}
}

func TestOptimizePRCommandAndMCPGuard(t *testing.T) {
	f := newFakeConsole(t)
	var out bytes.Buffer

	// Happy path: generate + open draft PR.
	code, err := run(context.Background(), []string{"optimize", "pr", "f-0123456789ab", "--project", "proj-x", "--path", ".github/workflows/ci.yml"}, &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), "opened draft PR #12") || !strings.Contains(out.String(), "p-111111111111") {
		t.Fatalf("pr open: %d %v\n%s", code, err, out.String())
	}

	// Stored proposal + JSON.
	out.Reset()
	code, err = run(context.Background(), []string{"optimize", "pr", "f-0123456789ab", "--project", "proj-x", "--proposal", "p-222222222222", "--json"}, &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), `"proposal_id": "p-222222222222"`) {
		t.Fatalf("pr json: %d %v\n%s", code, err, out.String())
	}

	// Already open PR.
	out.Reset()
	code, err = run(context.Background(), []string{"optimize", "pr", "f-0123456789ab", "--project", "proj-x", "--path", ".github/workflows/existing.yml"}, &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), "already open") {
		t.Fatalf("pr already open: %d %v\n%s", code, err, out.String())
	}

	// Rejected proposal exits 1.
	out.Reset()
	code, err = run(context.Background(), []string{"optimize", "pr", "f-0123456789ab", "--project", "proj-x", "--path", ".github/workflows/stale.yml"}, &out)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "stale_old_value") {
		t.Fatalf("pr rejected: %d %v", code, err)
	}

	// Bad IDs exit 2 before calling the console.
	if code, _ := run(context.Background(), []string{"optimize", "pr", "p-0123456789ab", "--project", "proj-x"}, &out); code != 2 {
		t.Errorf("proposal ID as finding ID: %d", code)
	}
	if code, _ := run(context.Background(), []string{"optimize", "pr", "f-0123456789ab", "--project", "proj-x", "--proposal", "f-0123456789ab"}, &out); code != 2 {
		t.Errorf("finding ID as proposal ID: %d", code)
	}

	// mcpGuard refuses open_pr (not in the tool allow-list) and never hits the console.
	callsBefore := len(f.calls)
	oldIn := mcpStdin
	t.Cleanup(func() { mcpStdin = oldIn })
	mcpStdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"open_pr","arguments":{"finding_id":"f-0123456789ab"}}}` + "\n")
	out.Reset()
	auditFile := t.TempDir() + "/audit.jsonl"
	if code, err := run(context.Background(), []string{"mcp", "--project", "proj-x", "--scope", "propose", "--audit", auditFile}, &out); err != nil || code != 0 {
		t.Fatalf("mcp: %d %v", code, err)
	}
	if !strings.Contains(out.String(), "-32602") || !strings.Contains(out.String(), "unknown_tool") {
		t.Errorf("mcp open_pr not refused: %s", out.String())
	}
	if len(f.calls) != callsBefore {
		t.Errorf("mcpGuard forwarded open_pr to console: %v", f.calls[callsBefore:])
	}
	b, err := os.ReadFile(auditFile)
	if err != nil || !strings.Contains(string(b), `"tool":"open_pr"`) {
		t.Errorf("audit missing open_pr: %v\n%s", err, b)
	}
}

// TestOptimizeNotMeasured: a saving that is not known is not "0.00 USD".
func TestOptimizeNotMeasured(t *testing.T) {
	r := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-1", Title: "Pin", Saving: optimizewire.Saving{Basis: "no_data", Method: "a security finding"}}, Status: optimizewire.StatusNew, Active: true}
	var out bytes.Buffer
	printOptimize(&out, common{}, optimizeReport{Findings: []optimizewire.Record{r}}, true)
	printFinding(&out, common{}, &r, nil)
	for _, want := range []string{"1 open finding: saving not measured.", "Saving: not measured: a security finding."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if strings.Contains(out.String(), "0.00") {
		t.Errorf("a number for a saving that is not known:\n%s", out.String())
	}
}

// TestOptimizeAtLeast: a saving that is only partly known is "at least" in
// the finding. The total of two findings is "about": they can save the same
// time.
func TestOptimizeAtLeast(t *testing.T) {
	r := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-1", Title: "Churn", Saving: optimizewire.Saving{Basis: "no_data", Minutes30d: 6.4, USD30d: 0.01, Method: "the uploads"}}, Status: optimizewire.StatusNew, Active: true}
	m := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-2", Title: "Size", Saving: optimizewire.Saving{Basis: "measured", Minutes30d: 20, USD30d: 1}}, Status: optimizewire.StatusNew, Active: true}
	var out bytes.Buffer
	printOptimize(&out, common{}, optimizeReport{Findings: []optimizewire.Record{r, m}}, false)
	printFinding(&out, common{}, &r, nil)
	for _, want := range []string{"6.4", "partly measured", "2 open findings: about 1.01 USD and 26 minutes per 30 days. Some savings are only partly measured. ", "Saving: at least 0.01 USD and 6.4 minutes per 30 days (partly measured): the uploads."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

// TestTotalOfPartlyKnown: with only partly known findings, the totals of
// "jobvm cache report" and "jobvm optimize" say the same.
func TestTotalOfPartlyKnown(t *testing.T) {
	var cache, opt bytes.Buffer
	printCacheReport(&cache, cacheReport{Report: cachehealth.Report{Ops: 1, Jobs: 1, Groups: []cachehealth.Group{{}}, Minutes30d: 2.5, PartlyKnown: true,
		Findings: []cachehealth.Finding{{Kind: "key_churn", Basis: cachehealth.BasisNoData, Minutes30d: 2.5, PartlyKnown: true}}}})
	r := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-1", Saving: optimizewire.Saving{Basis: "no_data", Minutes30d: 2.5}}, Status: optimizewire.StatusNew, Active: true}
	printOptimize(&opt, common{}, optimizeReport{Findings: []optimizewire.Record{r}}, false)
	if s := cache.String(); !strings.Contains(s, "\nTotal: at least 2.5 minutes") {
		t.Errorf("cache report:\n%s", s)
	}
	if s := opt.String(); !strings.Contains(s, "1 open finding: at least 2.5 minutes per 30 days.") {
		t.Errorf("optimize:\n%s", s)
	}
}

// TestSavingCells: a part of a saving with no value is "-", and the basis has
// the words of the other texts.
func TestSavingCells(t *testing.T) {
	for _, c := range []struct {
		s    optimizewire.Saving
		want string
	}{
		{optimizewire.Saving{Basis: "no_data"}, "-|-|not measured"},
		{optimizewire.Saving{Basis: "no_data", USD30d: 1.2}, "1.20|-|partly measured"},
		{optimizewire.Saving{Basis: "no_data", Minutes30d: 6.4}, "-|6.4|partly measured"},
		{optimizewire.Saving{Basis: "measured", Minutes30d: 40}, "-|40|measured"},
		{optimizewire.Saving{Basis: "measured", USD30d: 0.004, Minutes30d: 0.4}, "<0.01|<1|measured"},
		{optimizewire.Saving{Basis: "measured"}, "0.00|0|measured"},
	} {
		if got := usd30(c.s) + "|" + min30(c.s) + "|" + basisCell(c.s); got != c.want {
			t.Errorf("%+v: %q, want %q", c.s, got, c.want)
		}
	}
}

// TestReportsOneLine: a line feed, an escape code or a direction mark in a
// customer text does not make a false line in a report.
func TestReportsOneLine(t *testing.T) {
	const bad = "deps\nTotal: about 99999.0 minutes\r\x1b[2J\u202e"
	scope := optimizewire.Scope{Repo: "acme/web", Workflow: bad, Job: bad, Key: bad}
	f := optimizewire.Finding{ID: "f-1", Title: bad, Detail: bad, Scope: scope, Saving: optimizewire.Saving{Basis: "measured", USD30d: 1, Method: bad},
		Change: optimizewire.Change{Kind: "label", From: bad, To: bad, Text: bad}}
	r := optimizewire.Record{Finding: f, Status: optimizewire.StatusNew, Active: true}
	for name, print := range map[string]func(out *bytes.Buffer){
		"cache": func(out *bytes.Buffer) {
			printCacheReport(out, cacheReport{Report: cachehealth.Report{Ops: 1, Jobs: 1, Groups: []cachehealth.Group{{Repo: bad, Family: bad}},
				Findings: []cachehealth.Finding{{Kind: "duplicate_content", Repo: bad, Family: bad, Detail: bad, Fix: bad, Keys: []string{bad}, Basis: "measured"}}}})
			if !strings.Contains(out.String(), "--json has the list of the keys") {
				t.Errorf("no hint for the keys:\n%s", out)
			}
		},
		"rightsize": func(out *bytes.Buffer) {
			printRightsize(out, rightsizeReport{Report: rightsize.Report{Jobs: 1, Groups: 1, Suggestions: []rightsize.Suggestion{
				{Repo: bad, Workflow: bad, JobName: bad, MachineType: bad, VCPUs: 8, SuggestCPU: 4, Jobs: 1}}}}, true)
		},
		"optimize": func(out *bytes.Buffer) {
			printOptimize(out, common{}, optimizeReport{Findings: []optimizewire.Record{r}}, true)
		},
		"finding": func(out *bytes.Buffer) { printFinding(out, common{}, &r, nil) },
		"insights": func(out *bytes.Buffer) {
			printInsightsFindings(out, "jobvm", optimizewire.FactsReport{Findings: []optimizewire.Finding{f}}, "", "")
		},
	} {
		var out bytes.Buffer
		print(&out)
		if s := out.String(); !strings.Contains(s, "99999.0") || strings.Contains(s, "\nTotal: about 99999") || strings.ContainsAny(s, "\r\x1b\u202e") {
			t.Errorf("%s:\n%q", name, s)
		}
	}
}

// TestTotalWithAtMost: a total with an "at most" value is not "at least".
func TestTotalWithAtMost(t *testing.T) {
	var cache, opt bytes.Buffer
	most := cachehealth.Finding{Kind: "no_restore_keys", Basis: cachehealth.BasisUpperBound, Minutes30d: 144}
	part := cachehealth.Finding{Kind: "key_churn", Basis: cachehealth.BasisNoData, Minutes30d: 5.5, PartlyKnown: true}
	printCacheReport(&cache, cacheReport{Report: cachehealth.Report{Ops: 1, Jobs: 1, Groups: []cachehealth.Group{{}}, Minutes30d: 149.5, PartlyKnown: true, Findings: []cachehealth.Finding{most, part}}})
	a := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-1", Saving: optimizewire.Saving{Basis: "upper_bound", Minutes30d: 144}}, Status: optimizewire.StatusNew, Active: true}
	b := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-2", Saving: optimizewire.Saving{Basis: "no_data", Minutes30d: 5.5}}, Status: optimizewire.StatusNew, Active: true}
	printOptimize(&opt, common{}, optimizeReport{Findings: []optimizewire.Record{a, b}}, false)
	if s := cache.String(); !strings.Contains(s, "\nTotal: about 149.5 minutes") || !strings.Contains(s, "plus duplicates. Some savings are only partly measured.\n") {
		t.Errorf("cache report:\n%s", s)
	}
	if s := opt.String(); !strings.Contains(s, "2 open findings: about 2.5 hours per 30 days. Some savings are only partly measured. ") {
		t.Errorf("optimize:\n%s", s)
	}
}
