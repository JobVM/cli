// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/provider/forgetest"
)

// fakeRunners is the runner API of one repository (acme/web): the JIT
// config call, the list by name and the delete.
type fakeRunners struct {
	mu     sync.Mutex
	next   int64
	byName map[string]int64
	fail   int // when not 0, each answer has this status
	// failDelete is fail for the runner delete only.
	failDelete int
}

func (f *fakeRunners) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.byName[name]
	return ok
}

func (f *fakeRunners) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := f.fail
	if fail == 0 && r.Method == http.MethodDelete {
		fail = f.failDelete
	}
	if fail != 0 {
		w.WriteHeader(fail)
		w.Write([]byte(`{"message":"fake failure"}`))
		return
	}
	const base = "/repos/acme/web/actions/runners"
	switch {
	case r.Method == http.MethodPost && r.URL.Path == base+"/generate-jitconfig":
		var in struct {
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.next++
		f.byName[in.Name] = f.next
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"runner": map[string]any{"id": f.next, "name": in.Name}, "encoded_jit_config": "jit-secret-" + in.Name})
	case r.Method == http.MethodGet && r.URL.Path == base:
		list := []map[string]any{}
		if id, ok := f.byName[r.URL.Query().Get("name")]; ok {
			list = append(list, map[string]any{"id": id, "name": r.URL.Query().Get("name")})
		}
		json.NewEncoder(w).Encode(map[string]any{"runners": list})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, base+"/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, base+"/"), 10, 64)
		for n, v := range f.byName {
			if v == id {
				delete(f.byName, n)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message":"Not Found"}`))
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// TestForgeContract runs the forge port contract (provider/forgetest)
// on the GitHub adapter.
func TestForgeContract(t *testing.T) {
	fake := &fakeRunners{byName: map[string]int64{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	secret := []byte("webhook-secret")
	job := []byte(`{"action":"queued","workflow_job":{"id":11,"run_id":22,"labels":["jobvm/cpu=4"]},"repository":{"name":"web","owner":{"login":"acme"}},"installation":{"id":42}}`)
	ping := []byte(`{"zen":"Keep it logically awesome."}`)
	hdr := func(event string, body []byte) http.Header {
		h := http.Header{}
		h.Set("X-GitHub-Event", event)
		h.Set("X-Hub-Signature-256", sign256(secret, body))
		return h
	}
	forgetest.Run(t, forgetest.Harness{
		Forge:        Forge{Client: &Client{BaseURL: srv.URL, Tokens: StaticToken("ghs_test")}},
		Secret:       secret,
		JobWebhook:   forgetest.Webhook{Header: hdr("workflow_job", job), Body: job},
		Want:         provider.JobEvent{Action: "queued", JobID: 11, Owner: "acme", Repo: "web", Labels: []string{"jobvm/cpu=4"}},
		OtherWebhook: forgetest.Webhook{Header: hdr("ping", ping), Body: ping},
		Request: provider.CredentialRequest{
			Target: provider.ForgeTarget{Owner: "acme", Repo: "web", InstallationID: 42},
			Name:   "jobvm-forgetest-1", Labels: []string{"jobvm/cpu=4"},
		},
		Scope:      provider.ScopeJob,
		Registered: fake.has,
		Fail: func(status int) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.fail = status
		},
		FailDelete: func(status int) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.failDelete = status
		},
	})
}

// TestForgeAgentConfigKey keeps the metadata key that the agents read
// (startup.sh and startup-windows.ps1: jobvm-jit-config).
func TestForgeAgentConfigKey(t *testing.T) {
	md := Forge{}.AgentConfig(provider.RunnerCredential{Secret: "s"})
	if len(md) != 1 || md["jobvm-jit-config"] != "s" {
		t.Errorf("AgentConfig = %v, want only jobvm-jit-config", md)
	}
}

// Runner and RemoveRunner answer from the runner API. A missing runner is
// nil with no error. A delete of an unknown ID is not an error, and the
// checked delete tells that it removed nothing.
func TestForgeRunnerAndRemove(t *testing.T) {
	fr := &fakeRunners{byName: map[string]int64{"r1": 11}}
	srv := httptest.NewServer(fr)
	defer srv.Close()
	f := Forge{Client: &Client{BaseURL: srv.URL, Tokens: StaticToken("ghs_test")}}
	tgt := provider.ForgeTarget{Owner: "acme", Repo: "web"}
	r, err := f.Runner(t.Context(), tgt, "r1")
	if err != nil || r == nil || r.ID != 11 || r.Name != "r1" {
		t.Fatalf("runner %+v err %v", r, err)
	}
	if r, err := f.Runner(t.Context(), tgt, "none"); r != nil || err != nil {
		t.Errorf("missing runner %+v, %v; want nil, nil", r, err)
	}
	if deleted, err := f.RemoveRunnerChecked(t.Context(), tgt, 99); err != nil || deleted {
		t.Errorf("unknown ID: %v, %v", deleted, err)
	}
	if err := f.RemoveRunner(t.Context(), tgt, 99); err != nil {
		t.Errorf("unknown ID error %v; the client takes the HTTP 404 as done", err)
	}
	if err := f.RemoveRunner(t.Context(), tgt, 11); err != nil {
		t.Fatal(err)
	}
	if fr.has("r1") {
		t.Error("the runner is still there")
	}
}

// JobStatus and RerunJob call the job API of the repository. A client
// with no job calls gives an error.
func TestForgeJobStatusAndRerun(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/actions/jobs/7":
			w.Write([]byte(`{"status":"queued"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/web/actions/jobs/7/rerun":
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	f := Forge{Client: &Client{BaseURL: srv.URL, Tokens: StaticToken("ghs_test")}}
	tgt := provider.ForgeTarget{Owner: "acme", Repo: "web"}
	if st, err := f.JobStatus(t.Context(), tgt, 7); err != nil || st != "queued" {
		t.Errorf("status %q err %v", st, err)
	}
	if err := f.RerunJob(t.Context(), tgt, 7); err != nil {
		t.Errorf("rerun err %v", err)
	}
	if _, err := f.JobStatus(t.Context(), tgt, 8); !IsStatus(err, 404) {
		t.Errorf("status error %v, want the HTTP 404 unchanged", err)
	}
	if len(gotPaths) != 3 {
		t.Errorf("paths %v", gotPaths)
	}
	if _, err := (Forge{Client: runnersOnly{}}).JobStatus(t.Context(), tgt, 7); err == nil {
		t.Error("a client with no job calls must give an error")
	}
}

// runnersOnly is a RunnerAPI with no job calls.
type runnersOnly struct{ RunnerAPI }

// WorkflowRun, Workflow and RefExists call the repository API. A client
// error is not wrapped. A client with no such calls gives an error.
func TestForgeRepoReads(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/actions/runs/7":
			w.Write([]byte(`{"event":"push","head_branch":"main","repository":{"id":1}}`))
		case "/repos/acme/web/actions/workflows/5":
			w.Write([]byte(`{"id":5,"name":"ci","path":".github/workflows/ci.yml"}`))
		case "/repos/acme/web/git/ref/tags/v1":
			w.Write([]byte(`{"ref":"refs/tags/v1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	f := Forge{Client: &Client{BaseURL: srv.URL, Tokens: StaticToken("ghs_test")}}
	tgt := provider.ForgeTarget{Owner: "acme", Repo: "web"}
	ctx := t.Context()
	if run, err := f.WorkflowRun(ctx, tgt, 7); err != nil || run.Event != "push" || run.HeadBranch != "main" {
		t.Errorf("run %+v err %v", run, err)
	}
	if _, err := f.WorkflowRun(ctx, tgt, 8); !IsStatus(err, 404) {
		t.Errorf("run error %v, want the HTTP 404 unchanged", err)
	}
	if w, err := f.Workflow(ctx, tgt, 5); err != nil || w.Name != "ci" || w.Path != ".github/workflows/ci.yml" {
		t.Errorf("workflow %+v err %v", w, err)
	}
	if ok, err := f.RefExists(ctx, tgt, "tags/v1"); err != nil || !ok {
		t.Errorf("tag %v err %v", ok, err)
	}
	if ok, err := f.RefExists(ctx, tgt, "tags/v2"); err != nil || ok {
		t.Errorf("missing tag %v err %v", ok, err)
	}
	none := Forge{Client: runnersOnly{}}
	if _, err := none.WorkflowRun(ctx, tgt, 7); err == nil {
		t.Error("a client with no run call must give an error")
	}
}
