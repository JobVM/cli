// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/cost"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/spend"
	jobusage "github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/filestate"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

func TestGitHostAndToken(t *testing.T) {
	ctx := context.Background()

	hostCases := []struct {
		name        string
		envHost     string
		installHost string
		wantName    string
		wantErr     string
	}{
		{name: "default dotcom", wantName: "github.com"},
		{name: "env host", envHost: "ghes.example.com", installHost: "other.example.com", wantName: "ghes.example.com"},
		{name: "install host", installHost: "ghes.example.com", wantName: "ghes.example.com"},
		{name: "invalid env host", envHost: "http://bad/path", wantErr: "JOBVM_GITHUB_HOST"},
		{name: "invalid install host", installHost: "http://bad/path", wantErr: "the github_host of the install"},
	}
	for _, tc := range hostCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JOBVM_GITHUB_HOST", tc.envHost)
			h, err := cliHost(tc.installHost)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("cliHost() err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || h.Name() != tc.wantName {
				t.Fatalf("cliHost() = %v, %v", h.Name(), err)
			}
		})
	}

	t.Setenv("GITHUB_API_URL", "https://api.ghes.example.com")
	h, err := github.ParseHost("ghes.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if gh := cliGH(h); gh.BaseURL != "https://api.ghes.example.com" {
		t.Fatalf("cliGH BaseURL = %q", gh.BaseURL)
	}

	// githubToken priority: GITHUB_TOKEN -> GH_TOKEN -> gh CLI (--hostname for GHES).
	t.Setenv("GITHUB_TOKEN", "from-github-tok")
	t.Setenv("GH_TOKEN", "from-gh-tok")
	if got := githubToken(ctx, h); got != "from-github-tok" {
		t.Fatalf("githubToken(GITHUB_TOKEN) = %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "")
	if got := githubToken(ctx, h); got != "from-gh-tok" {
		t.Fatalf("githubToken(GH_TOKEN) = %q", got)
	}
	t.Setenv("GH_TOKEN", "")

	binDir := t.TempDir()
	argsFile := filepath.Join(binDir, "args.txt")
	ghBin := filepath.Join(binDir, "gh")
	_ = os.WriteFile(ghBin, []byte("#!/bin/sh\necho \"$*\" > \""+argsFile+"\"\necho cli-tok\n"), 0o700)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	dotcom, _ := github.ParseHost("")
	if got := githubToken(ctx, dotcom); got != "cli-tok" {
		t.Fatalf("githubToken(dotcom gh) = %q", got)
	}
	if b, _ := os.ReadFile(argsFile); strings.TrimSpace(string(b)) != "auth token" {
		t.Fatalf("dotcom gh args = %q", b)
	}
	if got := githubToken(ctx, h); got != "cli-tok" {
		t.Fatalf("githubToken(ghes gh) = %q", got)
	}
	if b, _ := os.ReadFile(argsFile); strings.TrimSpace(string(b)) != "auth token --hostname ghes.example.com" {
		t.Fatalf("ghes gh args = %q", b)
	}

	_ = os.WriteFile(ghBin, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	if got := githubToken(ctx, dotcom); got != "" {
		t.Fatalf("githubToken(failing gh) = %q, want empty", got)
	}
}

var (
	regTestDocOnce sync.Once
	testDocStatus  = provider.Pass
	testDocDiscErr error
)

type stubCLIDoctor struct{}

func (stubCLIDoctor) Discover(_ context.Context, o provider.DoctorOptions) (*provider.Install, []provider.Check, error) {
	if testDocDiscErr != nil {
		return nil, nil, testDocDiscErr
	}
	inst := &provider.Install{
		Provider: "testdoc",
		Name:     o.Name,
		GitLab: &provider.GitLabInstall{
			URL:      "https://gitlab.example",
			Projects: []string{"g/p"},
			Token:    func(context.Context) (string, error) { return "tok", nil },
		},
	}
	checks := []provider.Check{{
		ID:    "testdoc.one",
		Title: "Stub deployed check",
		Run: func(context.Context) provider.Result {
			return provider.Result{Status: testDocStatus, Reason: "stub, no-secret-access=" + o.Params["no-secret-access"]}
		},
	}}
	return inst, checks, nil
}

func TestDispatchDoctorStatusAndLogs(t *testing.T) {
	regTestDocOnce.Do(func() {
		provider.RegisterDoctor("testdoc", func() provider.Doctor { return stubCLIDoctor{} })
	})
	ctx := context.Background()
	t.Setenv("JOBVM_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")

	// Dispatch top-level cases.
	dispatchCases := []struct {
		args     []string
		wantCode int
		wantErr  bool
	}{
		{nil, 2, false},
		{[]string{"help"}, 0, false},
		{[]string{"--help"}, 0, false},
		{[]string{"-v"}, 0, false},
		{[]string{"--version"}, 0, false},
		{[]string{"setup"}, 2, true},
		{[]string{"license"}, 2, false},
		{[]string{"telemetry"}, 2, false},
		{[]string{"spend"}, 2, false},
		{[]string{"quota"}, 2, false},
		{[]string{"quota", "help"}, 0, false},
		{[]string{"cache"}, 2, false},
		{[]string{"status", "--provider", "homelab", "--project", "proj-p"}, 0, true},
		{[]string{"logs"}, 2, true},
		{[]string{"logs", "42", "43"}, 2, true},
		{[]string{"logs", "42", "--provider", "homelab", "--project", "proj-p"}, 2, true},
	}
	for _, tc := range dispatchCases {
		var out bytes.Buffer
		code, err := run(ctx, tc.args, &out)
		if code != tc.wantCode || (err != nil) != tc.wantErr {
			t.Errorf("run(%v) = (%d, %v), want (%d, err=%v)", tc.args, code, err, tc.wantCode, tc.wantErr)
		}
	}

	var m multi
	if err := m.Set("acme/a, acme/b"); err != nil || m.String() != "acme/a,acme/b" {
		t.Fatalf("multi = %q, %v", m.String(), err)
	}

	// Doctor command branches.
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"not found"}`))
	}))
	defer ghSrv.Close()
	t.Setenv("GITHUB_API_URL", ghSrv.URL)
	t.Setenv("GITHUB_TOKEN", "stub-gh-tok")

	envFile := filepath.Join(t.TempDir(), "jobvm.env")
	_ = os.WriteFile(envFile, []byte("JOBVM_PROVIDER=homelab\nJOBVM_ALLOWED_OWNERS=acme\nGITHUB_TOKEN=stub\n"), 0o600)

	testDocStatus = provider.Pass
	testDocDiscErr = nil
	docCases := []struct {
		name     string
		args     []string
		status   provider.Status
		discErr  error
		envHost  string
		wantCode int
		wantErr  bool
		wantSub  string
	}{
		{name: "bad flag", args: []string{"--nope"}, wantCode: 2, wantErr: true},
		{name: "bad stage", args: []string{"--stage", "nope"}, wantCode: 2, wantErr: true},
		{name: "gcp missing project", args: []string{"--provider", "gcp"}, wantCode: 2, wantErr: true},
		{name: "bad run-test repo", args: []string{"--provider", "testdoc", "--run-test", "bad"}, wantCode: 2, wantErr: true},
		{name: "unknown provider", args: []string{"--provider", "unknown"}, wantCode: 2, wantErr: true},
		{name: "provider without preflight", args: []string{"--provider", "testdoc", "--stage", "preflight"}, wantCode: 2, wantErr: true},
		{name: "discover error", args: []string{"--provider", "testdoc"}, discErr: errors.New("disc fail"), wantCode: 2, wantErr: true},
		{name: "bad github host", args: []string{"--provider", "testdoc"}, envHost: "http://bad/x", wantCode: 2, wantErr: true},
		{name: "homelab preflight pass", args: []string{"--provider", "homelab", "--env-file", envFile, "--stage", "preflight", "--only", "pre.hl.env"}, wantCode: 0, wantSub: "local host"},
		{name: "testdoc deployed text pass", args: []string{"--provider", "testdoc", "--stage", "deployed", "--no-secret-access", "--only", "testdoc.one", "-v"}, status: provider.Pass, wantCode: 0, wantSub: "no-secret-access=true"},
		{name: "testdoc deployed json", args: []string{"--provider", "testdoc", "--stage", "deployed", "--json", "--only", "testdoc.one"}, status: provider.Pass, wantCode: 0, wantSub: `"testdoc.one"`},
		{name: "testdoc deployed fail code 1", args: []string{"--provider", "testdoc", "--stage", "deployed", "--only", "testdoc.one"}, status: provider.Fail, wantCode: 1},
		{name: "first-job run-test", args: []string{"--provider", "testdoc", "--stage", "first-job", "--only", "none", "--run-test", "acme/app", "--workflow", "ci.yml", "--run-timeout", "1s"}, status: provider.Pass, wantCode: 1, wantSub: "gh.run-test"},
	}
	for _, tc := range docCases {
		t.Run(tc.name, func(t *testing.T) {
			testDocStatus = tc.status
			if testDocStatus == "" {
				testDocStatus = provider.Pass
			}
			testDocDiscErr = tc.discErr
			t.Setenv("JOBVM_GITHUB_HOST", tc.envHost)
			var out bytes.Buffer
			code, err := doctor(ctx, tc.args, &out)
			if code != tc.wantCode || (err != nil) != tc.wantErr {
				t.Fatalf("doctor(%v) = (%d, %v), want (%d, err=%v)\nout:\n%s", tc.args, code, err, tc.wantCode, tc.wantErr, out.String())
			}
			if tc.wantSub != "" && !strings.Contains(out.String(), tc.wantSub) {
				t.Errorf("doctor output missing %q:\n%s", tc.wantSub, out.String())
			}
		})
	}

	// printStatus: VMs (spot + warm pool + other install), task queue error, missing token, and GitHub API error.
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	fErr := newFakeAPI()
	fErr.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = errors.New("compute down")
	var out bytes.Buffer
	if err := printStatus(ctx, fErr, nil, "", common{provider: "gcp", project: "test-proj", region: "us-central1", name: "jobvm"}, &out, now); err == nil {
		t.Fatal("printStatus with failing ListRunners succeeded")
	}

	f := newFakeAPI()
	f.get["https://run.googleapis.com/v2/projects/test-proj/locations/us-central1/services/jobvm-controller"] = map[string]any{"name": "jobvm-controller"}
	f.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = map[string]any{
		"items": map[string]any{
			"zones/us-central1-a": map[string]any{"instances": []any{
				map[string]any{
					"name": "jobvm-1", "status": "RUNNING", "zone": "zones/us-central1-a",
					"machineType":       "zones/us-central1-a/machineTypes/n2d-standard-2",
					"creationTimestamp": "2026-12-05T09:55:00Z",
					"scheduling":        map[string]any{"provisioningModel": "SPOT"},
					"labels":            map[string]any{"jobvm": "runner", "jobvm-install": "jobvm", "jobvm-owner": "acme", "jobvm-repo": "app", "jobvm-workflow": "ci"},
				},
				map[string]any{
					"name": "jobvm-p-warm-1", "status": "RUNNING", "zone": "zones/us-central1-a",
					"machineType":       "zones/us-central1-a/machineTypes/n2d-standard-2",
					"creationTimestamp": "2026-12-05T09:50:00Z",
					"labels":            map[string]any{"jobvm": "pool", "jobvm-install": "jobvm"},
				},
				map[string]any{
					"name": "other-1", "status": "RUNNING", "zone": "zones/us-central1-a",
					"labels": map[string]any{"jobvm": "runner", "jobvm-install": "other"},
				},
			}},
		},
	}
	c := common{provider: "gcp", project: "test-proj", region: "us-central1", name: "jobvm", repos: multi{"acme/app"}}
	out.Reset()
	if err := printStatus(ctx, f, &core.GH{BaseURL: ghSrv.URL}, "", c, &out, now); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"VMs: 2", "spot", "(warm pool)", "tasks:", "queued jobs: no GitHub token"} {
		if !strings.Contains(out.String(), sub) {
			t.Errorf("printStatus missing %q:\n%s", sub, out.String())
		}
	}
	out.Reset()
	if err := printStatus(ctx, f, &core.GH{BaseURL: ghSrv.URL}, "tok", c, &out, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "acme/app:") {
		t.Errorf("printStatus expected repo error line:\n%s", out.String())
	}

	// printLogs: live VM (serial ok and error) and gone VM (Cloud Logging lines + ReadLogs error).
	fLogs := newFakeAPI()
	fLogs.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = map[string]any{
		"items": map[string]any{"zones/us-central1-a": map[string]any{"instances": []any{
			map[string]any{"name": "jobvm-42", "zone": "https://www.googleapis.com/compute/v1/projects/test-proj/zones/us-central1-a"},
		}}},
	}
	out.Reset()
	if err := printLogs(ctx, fLogs, c, "42", false, time.Hour, &out, now); err == nil {
		t.Fatal("printLogs missing serial output succeeded")
	}
	fLogs.get["https://compute.googleapis.com/compute/v1/projects/test-proj/zones/us-central1-a/instances/jobvm-42/serialPort"] = map[string]any{
		"contents": "2026-12-05T09:56:00Z jobvm-agent: started\n",
	}
	out.Reset()
	if err := printLogs(ctx, fLogs, c, "42", false, time.Hour, &out, now); err != nil || !strings.Contains(out.String(), "serial console, 1 lines") {
		t.Fatalf("printLogs live = %v\n%s", err, out.String())
	}

	// Gone VM: numeric job ID and non-numeric pool VM name.
	fGone := newFakeAPI()
	fGone.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	fGone.logs[`resource.type="gce_instance"`] = []map[string]any{
		{"timestamp": "2026-12-05T09:56:00Z", "logName": "projects/test-proj/logs/google_metadata_script_runner", "textPayload": "2026-12-05T09:56:00Z jobvm-agent: done"},
	}
	fGone.logs[`resource.type="cloud_run_revision"`] = []map[string]any{
		{"timestamp": "2026-12-05T09:55:00Z", "severity": "INFO", "jsonPayload": map[string]any{"message": "launch ok"}},
	}
	for _, arg := range []string{"99", "jobvm-p-warm-1"} {
		out.Reset()
		if err := printLogs(ctx, fGone, c, arg, false, time.Hour, &out, now); err != nil {
			t.Fatalf("printLogs(%s) = %v", arg, err)
		}
		if !strings.Contains(out.String(), "VM log lines: 1") || !strings.Contains(out.String(), "controller lines: 1") {
			t.Errorf("printLogs(%s) output:\n%s", arg, out.String())
		}
	}
}

func TestOptimizeAPIAndMCP(t *testing.T) {
	ctx := context.Background()

	// checkConsoleURL table tests.
	for _, tc := range []struct {
		u       string
		wantErr bool
	}{
		{"https://ctl.example.com", false},
		{"http://localhost:8080", false},
		{"http://127.0.0.1:9000", false},
		{"http://ctl.example.com", true},
		{"", true},
		{"://bad", true},
	} {
		if err := checkConsoleURL(tc.u); (err != nil) != tc.wantErr {
			t.Errorf("checkConsoleURL(%q) = %v, wantErr %v", tc.u, err, tc.wantErr)
		}
	}

	// optimizeTarget branches.
	t.Setenv("JOBVM_CONSOLE_URL", "https://ctl.example.com/console/")
	t.Setenv("JOBVM_CONSOLE_TOKEN", "tok")
	api, err := optimizeTarget(ctx, common{provider: "homelab"}, "")
	if err != nil || api.Base != "https://ctl.example.com" || api.Token != "tok" {
		t.Fatalf("optimizeTarget(env) = %+v, %v", api, err)
	}
	t.Setenv("JOBVM_CONSOLE_URL", "http://remote.example.com")
	if _, err := optimizeTarget(ctx, common{provider: "homelab"}, ""); err == nil {
		t.Fatal("optimizeTarget insecure URL succeeded")
	}
	t.Setenv("JOBVM_CONSOLE_URL", "")
	t.Setenv("JOBVM_CONSOLE_TOKEN", "")
	if _, err := optimizeTarget(ctx, common{provider: "homelab"}, ""); err == nil {
		t.Fatal("optimizeTarget homelab without env succeeded")
	}

	// consoleAPI HTTP responses.
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch mode {
		case "ok":
			_, _ = w.Write([]byte(`{"truncated":true,"data":{"n":7}}`))
		case "status":
			_, _ = w.Write([]byte(`{"id":"f-010203040506","status":"accepted"}`))
		case "badjson":
			_, _ = w.Write([]byte(`{`))
		case "404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		case "unauth":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
		case "off":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"off","message":"disabled"}}`))
		case "toolerr":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"bad_id","message":"no finding"}}`))
		}
	}))
	defer srv.Close()

	ca := &consoleAPI{Base: srv.URL, Token: "tok", HTTP: srv.Client()}
	if _, err := ca.Call(ctx, "list_findings", make(chan int)); err == nil {
		t.Fatal("Call channel succeeded")
	}
	raw, err := ca.Call(ctx, "list_findings", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct{ N int }
	if trunc, err := envelopeData(raw, &decoded); err != nil || !trunc || decoded.N != 7 {
		t.Fatalf("envelopeData() = %v, %+v, %v", trunc, decoded, err)
	}
	if _, err := envelopeData(json.RawMessage(`{`), &decoded); err == nil {
		t.Fatal("envelopeData bad outer JSON succeeded")
	}
	if _, err := envelopeData(json.RawMessage(`{"data":"wrong"}`), &decoded); err == nil {
		t.Fatal("envelopeData bad inner JSON succeeded")
	}

	mode = "status"
	if rec, err := ca.SetStatus(ctx, "f-010203040506", "accepted", "ok", false); err != nil || rec.Status != "accepted" {
		t.Fatalf("SetStatus() = %+v, %v", rec, err)
	}
	mode = "badjson"
	if _, err := ca.SetStatus(ctx, "f-010203040506", "accepted", "", false); err == nil {
		t.Fatal("SetStatus bad json succeeded")
	}
	for _, m := range []string{"404", "500", "unauth", "off", "toolerr"} {
		mode = m
		if _, err := ca.Call(ctx, "t", map[string]any{}); err == nil {
			t.Errorf("Call(%s) succeeded", m)
		}
	}

	// mcpServer.Serve JSON-RPC 2.0 protocol table test.
	ms := &mcpServer{
		Version: "1.0.0",
		Call: func(_ context.Context, tool string, _ json.RawMessage) (json.RawMessage, error) {
			switch tool {
			case "unknown":
				return nil, &optimizewire.ToolError{Code: "unknown_tool", Message: "unknown"}
			case "refused":
				return nil, &optimizewire.ToolError{Code: "scope", Message: "read only"}
			case "boom":
				return nil, errors.New("network error")
			default:
				return json.RawMessage(`{"data":{"ok":true}}`), nil
			}
		},
	}
	input := strings.Join([]string{
		"",
		"{bad-json",
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"unknown"}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"refused"}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"boom"}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_findings","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"no/such"}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := ms.Serve(ctx, strings.NewReader(input), &out); err != nil {
		t.Fatalf("mcpServer.Serve() = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 12 {
		t.Fatalf("mcpServer answers = %d, want 12:\n%s", len(lines), out.String())
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := ms.Serve(cctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &out); err == nil {
		t.Fatal("mcpServer.Serve cancelled ctx succeeded")
	}
}

func TestVersionBranches(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer

	if code, err := versionCmd(ctx, []string{"--json"}, &out); code != 0 || err != nil || !strings.Contains(out.String(), `"cli"`) {
		t.Fatalf("versionCmd --json = %d, %v, %q", code, err, out.String())
	}
	if code, err := versionCmd(ctx, []string{"--nope"}, &out); code != 2 || err == nil {
		t.Fatal("versionCmd bad flag succeeded")
	}
	if code, err := versionCmd(ctx, []string{"--project", ""}, &out); code != 2 || err == nil {
		t.Fatal("versionCmd empty project succeeded")
	}
	if code, err := versionCmd(ctx, []string{"--project", "proj-p", "--provider", "homelab"}, &out); code != 2 || err == nil {
		t.Fatal("versionCmd homelab succeeded")
	}

	c := common{provider: "gcp", project: "test-proj", region: "us-central1", name: "jobvm"}
	// Missing service.
	if code, err := printVersions(ctx, newFakeAPI(), http.DefaultClient, c, false, &out); code != 2 || err == nil {
		t.Fatalf("printVersions missing service = %d, %v", code, err)
	}

	verMode := "err"
	verSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch verMode {
		case "err":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "dev":
			_, _ = w.Write([]byte(`{"version":"dev"}`))
		case "mismatch":
			_, _ = w.Write([]byte(`{"version":"1.0.0"}`))
		case "match":
			_, _ = w.Write([]byte(`{"version":"1.0.0"}`))
		}
	}))
	defer verSrv.Close()

	makeAPI := func(modVer string) *fakeAPI {
		f := newFakeAPI()
		env := []any{map[string]any{"name": "JOBVM_SERVICE_URL", "value": verSrv.URL}}
		if modVer != "" {
			env = append(env, map[string]any{"name": "JOBVM_VERSION", "value": modVer})
		}
		f.get["https://run.googleapis.com/v2/projects/test-proj/locations/us-central1/services/jobvm-controller"] = map[string]any{
			"name":     "jobvm-controller",
			"uri":      verSrv.URL,
			"template": map[string]any{"containers": []any{map[string]any{"image": "img:1.0.0", "env": env}}},
		}
		return f
	}

	out.Reset()
	if code, err := printVersions(ctx, makeAPI(""), verSrv.Client(), c, true, &out); code != 0 || err != nil || !strings.Contains(out.String(), `"controller_error"`) {
		t.Fatalf("printVersions json err = %d, %v, %s", code, err, out.String())
	}
	out.Reset()
	if code, err := printVersions(ctx, makeAPI(""), verSrv.Client(), c, false, &out); code != 1 || err != nil || !strings.Contains(out.String(), "release: unknown") {
		t.Fatalf("printVersions unknown release = %d, %v, %s", code, err, out.String())
	}
	verMode = "mismatch"
	out.Reset()
	if code, err := printVersions(ctx, makeAPI("0.9.0"), verSrv.Client(), c, false, &out); code != 1 || err != nil || !strings.Contains(out.String(), "mismatch:") {
		t.Fatalf("printVersions mismatch = %d, %v, %s", code, err, out.String())
	}
	verMode = "match"
	out.Reset()
	if code, err := printVersions(ctx, makeAPI("1.0.0"), verSrv.Client(), c, false, &out); code != 0 || err != nil {
		t.Fatalf("printVersions match = %d, %v, %s", code, err, out.String())
	}
}

func TestLicenseTelemetryUsageSpendBranches(t *testing.T) {
	ctx := context.Background()
	t.Setenv("JOBVM_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")

	// licenseEnvTarget on homelab and unknown provider.
	ef := filepath.Join(t.TempDir(), "jobvm.env")
	_ = os.WriteFile(ef, []byte("JOBVM_LICENSE_ENFORCE=true\n"), 0o600)
	if v, ok := licenseEnvTarget(ctx, common{provider: "homelab"}, ef); !ok || v["JOBVM_LICENSE_ENFORCE"] != "true" {
		t.Errorf("licenseEnvTarget(homelab) = %q, %v", v, ok)
	}
	if _, ok := licenseEnvTarget(ctx, common{provider: "homelab"}, filepath.Join(t.TempDir(), "no.env")); ok {
		t.Error("licenseEnvTarget(missing env) = true")
	}
	if _, ok := licenseEnvTarget(ctx, common{provider: "other"}, ""); ok {
		t.Error("licenseEnvTarget(other) = true")
	}

	// writeLicense branches.
	var out bytes.Buffer
	fTrue, fFalse := true, false
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for _, enf := range []*bool{&fFalse, &fTrue} {
		out.Reset()
		writeLicense(&out, common{}, license.Status{
			InstallID:   "inst-1",
			Lease:       &license.Lease{LeaseID: "l1", LicenseID: "lic-12345678", Tier: "team", JobLimit: 5000, IssuedAt: now, ExpiresAt: now.Add(24 * time.Hour)},
			LastRefresh: now,
			ClockBehind: true,
			Stale:       true,
			Degraded:    true,
			Enforce:     enf,
		}, true)
		if !strings.Contains(out.String(), "clock is behind") || !strings.Contains(out.String(), "7 days or more") || !strings.Contains(out.String(), "Degraded mode") {
			t.Errorf("writeLicense(%v) =\n%s", *enf, out.String())
		}
	}

	// licenseCmd validation and homelab status.
	stDir := t.TempDir()
	hlEnv := filepath.Join(t.TempDir(), "hl.env")
	_ = os.WriteFile(hlEnv, []byte("JOBVM_STATE_DIR="+stDir+"\n"), 0o600)

	licCases := []struct {
		args     []string
		wantCode int
		wantErr  bool
	}{
		{[]string{"help"}, 2, false},
		{[]string{"unknown"}, 2, true},
		{[]string{"status", "--nope"}, 2, true},
		{[]string{"status", "extra"}, 2, true},
		{[]string{"extend"}, 2, true},
		{[]string{"install"}, 2, true},
		{[]string{"install", filepath.Join(t.TempDir(), "missing.lease")}, 1, true},
		{[]string{"status", "--provider", "gcp"}, 2, true},
		{[]string{"status", "--provider", "other"}, 1, true},
		{[]string{"status", "--provider", "homelab", "--env-file", hlEnv}, 0, false},
		{[]string{"status", "--provider", "homelab", "--env-file", hlEnv, "--json"}, 0, false},
	}
	for _, tc := range licCases {
		out.Reset()
		code, err := licenseCmd(ctx, tc.args, &out)
		if code != tc.wantCode || (err != nil) != tc.wantErr {
			t.Errorf("licenseCmd(%v) = (%d, %v), want (%d, err=%v)", tc.args, code, err, tc.wantCode, tc.wantErr)
		}
	}

	// telemetryCmd validation, schemaLine, show and history on homelab state store.
	if schemaLine("1.3") == schemaLine("1.2") || schemaLine("1.2") == schemaLine("1.1") {
		t.Error("schemaLine versions did not differ")
	}
	telCases := []struct {
		args     []string
		wantCode int
		wantErr  bool
	}{
		{[]string{"help"}, 2, false},
		{[]string{"unknown"}, 2, true},
		{[]string{"show", "--nope"}, 2, true},
		{[]string{"show", "extra"}, 2, true},
		{[]string{"show", "--provider", "gcp"}, 2, true},
		{[]string{"show", "--provider", "other"}, 1, true},
		{[]string{"history", "--provider", "homelab", "--env-file", hlEnv}, 0, false},
		{[]string{"history", "--provider", "homelab", "--env-file", hlEnv, "--json"}, 0, false},
	}
	for _, tc := range telCases {
		out.Reset()
		code, err := telemetryCmd(ctx, tc.args, &out)
		if code != tc.wantCode || (err != nil) != tc.wantErr {
			t.Errorf("telemetryCmd(%v) = (%d, %v), want (%d, err=%v)", tc.args, code, err, tc.wantCode, tc.wantErr)
		}
	}
	st := &filestate.FileState{Dir: stDir}
	out.Reset()
	_, _ = telemetryShow(ctx, st, "production", false, &out)
	if !strings.Contains(out.String(), "did not write its state yet") {
		t.Errorf("telemetryShow empty =\n%s", out.String())
	}
	var _ = vendortel.Record{}

	// usageCmd validation, homelab execution, and writeUsage levels.
	for _, args := range [][]string{
		{"--nope"},
		{"--months", "0"},
		{"--months", "121"},
		{"--provider", "gcp"},
	} {
		out.Reset()
		if code, err := usageCmd(ctx, args, &out); code != 2 || err == nil {
			t.Errorf("usageCmd(%v) = %d, %v", args, code, err)
		}
	}
	out.Reset()
	if code, err := usageCmd(ctx, []string{"--provider", "other"}, &out); code != 1 || err == nil {
		t.Errorf("usageCmd(other) = %d, %v", code, err)
	}
	out.Reset()
	if code, err := usageCmd(ctx, []string{"--provider", "homelab", "--env-file", hlEnv, "--months", "2"}, &out); code != 0 || err != nil {
		t.Errorf("usageCmd(homelab) = %d, %v", code, err)
	}
	for _, lvl := range []string{jobusage.LevelWarning, jobusage.LevelOver} {
		out.Reset()
		writeUsage(&out, jobusage.Report{Level: lvl, Months: []jobusage.MonthCount{{Month: "2026-12", Jobs: 5}}, Tier: jobusage.Tiers[0]})
		if !strings.Contains(out.String(), "limit is reached") {
			t.Errorf("writeUsage(%s) =\n%s", lvl, out.String())
		}
	}

	// spendCmd validation, non-gcp error, resume when not stopped, and writeSpendStatus branches.
	for _, tc := range []struct {
		args     []string
		wantCode int
		wantErr  bool
	}{
		{[]string{"-h"}, 0, false},
		{[]string{"status", "--nope"}, 2, true},
		{[]string{"unknown"}, 2, true},
		{[]string{"status", "--provider", "gcp"}, 2, true},
		{[]string{"status", "--provider", "homelab"}, 1, true},
	} {
		out.Reset()
		if code, err := spendCmd(ctx, tc.args, &out); code != tc.wantCode || (err != nil) != tc.wantErr {
			t.Errorf("spendCmd(%v) = (%d, %v)", tc.args, code, err)
		}
	}

	origSpendTarget := spendTarget
	t.Cleanup(func() { spendTarget = origSpendTarget })
	spendTarget = func(context.Context, common) (provider.StateStore, string, gcpdoctor.SpendSettings, error) {
		return st, "production", gcpdoctor.SpendSettings{PushSA: "sa@test-proj.iam.gserviceaccount.com"}, nil
	}
	out.Reset()
	if code, err := spendCmd(ctx, []string{"resume", "--project", "test-proj"}, &out); code != 0 || err != nil || !strings.Contains(out.String(), "Nothing to do") {
		t.Fatalf("spendCmd(resume not stopped) = %d, %v, %s", code, err, out.String())
	}

	for _, active := range []bool{true, false} {
		out.Reset()
		stObj := spend.Stop{
			LastNotice:   now,
			CostAmount:   95,
			BudgetAmount: 100,
			Currency:     "USD",
			ResumedAt:    now,
			ResumedBy:    "operator",
			ResumedUntil: now.Add(24 * time.Hour),
		}
		if active {
			stObj.Stopped = true
			stObj.Since = now.Add(-time.Hour)
			stObj.Until = now.Add(time.Hour)
		}
		s := spend.Status{
			Now:     now,
			State:   "active",
			Totals:  spend.Totals{Date: "2026-12-17", Month: "2026-12", Owners: map[string]float64{"acme": 10}},
			Stop:    stObj,
			Reasons: []string{"soft limit reached"},
		}
		s.Limits.DailyUSD, s.Limits.MonthlyUSD, s.Limits.StopRatio = 50, 500, 1.0
		s.Limits.Owners = map[string]float64{"other": 100}
		s.Caps.MaxVMs, s.Caps.MaxVCPUs = 10, 40
		writeSpendStatus(&out, common{}, s, !active)
		if active && !strings.Contains(out.String(), "ACTIVE") {
			t.Errorf("writeSpendStatus(active) =\n%s", out.String())
		}
		if !active && !strings.Contains(out.String(), "on at 100%") {
			t.Errorf("writeSpendStatus(budget on) =\n%s", out.String())
		}
	}
}

type stubCostOnly struct {
	recs []provider.CostRecord
	err  error
}

func (s stubCostOnly) Estimates(context.Context, provider.CostQuery) ([]provider.CostRecord, error) {
	return s.recs, s.err
}

type stubFullCost struct {
	stubCostOnly
	billErr error
	realErr error
}

func (s stubFullCost) Billing(context.Context, provider.CostQuery) ([]provider.BillingRow, error) {
	return nil, s.billErr
}

func (s stubFullCost) RealCosts(context.Context, provider.CostQuery) ([]provider.RealCost, error) {
	return nil, s.realErr
}

func TestCostEventsAndCacheBranches(t *testing.T) {
	ctx := context.Background()
	t.Setenv("JOBVM_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	var out bytes.Buffer

	// costCmd validation and helper branches.
	for _, args := range [][]string{
		{"--nope"},
		{"--real", "--billing-table", "p.d.t", "--project", "proj-p"},
		{"--by", "job", "--project", "proj-p"},
		{"--repo", "a/b,c/d", "--project", "proj-p"},
		{"--since", "bad", "--project", "proj-p"},
		{"--provider", "gcp"},
		{"--real", "--provider", "homelab"},
	} {
		out.Reset()
		if code, err := costCmd(ctx, args, &out); code != 2 || err == nil {
			t.Errorf("costCmd(%v) = %d, %v", args, code, err)
		}
	}

	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	q := provider.CostQuery{Project: "test-proj", Since: now.Add(-24 * time.Hour), BillingTable: "p.d.t", BillingView: "p.d.v"}
	if code, err := printRealCost(ctx, stubCostOnly{}, q, cost.ByRepo, 0, false, &out, now); code != 2 || err == nil {
		t.Errorf("printRealCost non-RealCostSource = %d, %v", code, err)
	}
	if code, err := printRealCost(ctx, stubFullCost{realErr: errors.New("bq")}, q, cost.ByRepo, 0, false, &out, now); code != 1 || err == nil {
		t.Errorf("printRealCost realErr = %d, %v", code, err)
	}
	if code, err := printRealCost(ctx, stubFullCost{stubCostOnly: stubCostOnly{err: errors.New("logs")}}, q, cost.ByRepo, 0, false, &out, now); code != 1 || err == nil {
		t.Errorf("printRealCost estErr = %d, %v", code, err)
	}
	if code, err := printRealCost(ctx, stubFullCost{}, q, "bad-by", 0, false, &out, now); code != 2 || err == nil {
		t.Errorf("printRealCost bad by = %d, %v", code, err)
	}
	out.Reset()
	if code, err := printRealCost(ctx, stubFullCost{}, q, cost.ByDay, 0, true, &out, now); code != 0 || err != nil {
		t.Errorf("printRealCost json = %d, %v", code, err)
	}

	if code, err := printCost(ctx, stubCostOnly{err: errors.New("logs")}, q, cost.ByRepo, false, &out, now); code != 1 || err == nil {
		t.Errorf("printCost estErr = %d, %v", code, err)
	}
	if code, err := printCost(ctx, stubCostOnly{}, q, cost.ByRepo, false, &out, now); code != 2 || err == nil {
		t.Errorf("printCost non-BillingSource = %d, %v", code, err)
	}
	if code, err := printCost(ctx, stubFullCost{billErr: errors.New("bq")}, q, cost.ByRepo, false, &out, now); code != 1 || err == nil {
		t.Errorf("printCost billErr = %d, %v", code, err)
	}

	// eventsCmd and cacheCmd branches.
	for _, args := range [][]string{
		{"--nope"},
		{"--since", "bad", "--project", "proj-p"},
		{"--event", "no.such.event", "--project", "proj-p"},
		{"--list", "-1", "--project", "proj-p"},
		{"--max", "0", "--project", "proj-p"},
		{"--provider", "gcp"},
	} {
		out.Reset()
		if code, err := eventsCmd(ctx, args, &out); code != 2 || err == nil {
			t.Errorf("eventsCmd(%v) = %d, %v", args, code, err)
		}
	}
	// Default eventSource refuses non-gcp provider.
	out.Reset()
	if code, err := eventsCmd(ctx, []string{"--provider", "homelab"}, &out); code != 1 || err == nil {
		t.Errorf("eventsCmd(homelab) = %d, %v", code, err)
	}

	for _, args := range [][]string{
		{"report", "--nope"},
		{"report", "--since", "bad", "--project", "proj-p"},
		{"report", "--max", "0", "--project", "proj-p"},
		{"report", "--provider", "gcp"},
	} {
		out.Reset()
		if code, err := cacheCmd(ctx, args, &out); code != 2 || err == nil {
			t.Errorf("cacheCmd(%v) = %d, %v", args, code, err)
		}
	}
	out.Reset()
	if code, err := cacheCmd(ctx, []string{"report", "--provider", "homelab"}, &out); code != 1 || err == nil {
		t.Errorf("cacheCmd(homelab) = %d, %v", code, err)
	}

	// printEvents and printCacheReport direct formatting branches.
	out.Reset()
	printEvents(&out, eventsReport{Install: "jobvm", Since: now, Read: 0, Truncated: true})
	if !strings.Contains(out.String(), "No events.") || !strings.Contains(out.String(), "Note: the read stopped") {
		t.Errorf("printEvents empty/truncated =\n%s", out.String())
	}
	out.Reset()
	printEvents(&out, eventsReport{
		Install: "jobvm", Since: now, Read: 1,
		Counts: []events.Count{{Event: "vm.deleted", Reason: "done", N: 1}},
		Events: []events.Record{{Time: now, Event: "vm.deleted", Reason: "done", Runner: "r-1"}},
	})
	if !strings.Contains(out.String(), "r-1") {
		t.Errorf("printEvents runner fallback =\n%s", out.String())
	}

	out.Reset()
	printCacheReport(&out, cacheReport{Install: "jobvm", Since: now, Truncated: true})
	if !strings.Contains(out.String(), "No cache.op events") || !strings.Contains(out.String(), "Note: there are more events than --max") {
		t.Errorf("printCacheReport empty =\n%s", out.String())
	}
	out.Reset()
	printCacheReport(&out, cacheReport{
		Install: "jobvm", Since: now,
		Report: cachehealth.Report{
			Groups: []cachehealth.Group{{Repo: "acme/app", Family: "go-", Lookups: 4, HitRate: 0.75, MissCostKnown: true, MissCostMS: 12000}},
		},
	})
	if !strings.Contains(out.String(), "No findings.") || !strings.Contains(out.String(), "12.0") {
		t.Errorf("printCacheReport no findings =\n%s", out.String())
	}
}
