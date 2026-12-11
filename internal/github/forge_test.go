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
