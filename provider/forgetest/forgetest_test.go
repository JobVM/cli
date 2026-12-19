// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package forgetest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/jobvm/cli/provider"
)

// memForge is a forge in memory with a credential per label set (the
// GitLab model). It shows that the contract does not need one job per
// runner.
type memForge struct {
	mu      sync.Mutex
	runners map[string]bool
}

func sig(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (f *memForge) ParseWebhook(h http.Header, body, secret []byte) (*provider.JobEvent, error) {
	if len(secret) == 0 || !hmac.Equal([]byte(h.Get("Sig")), []byte(sig(secret, body))) {
		return nil, provider.ErrBadSignature
	}
	if h.Get("Kind") != "job" {
		return nil, provider.ErrNotJobEvent
	}
	var ev provider.JobEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

func (f *memForge) RunnerCredential(_ context.Context, r provider.CredentialRequest) (*provider.RunnerCredential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runners[r.Name] = true
	return &provider.RunnerCredential{Scope: provider.ScopeLabelSet, Name: r.Name, Secret: "glrt-memtoken"}, nil
}

func (f *memForge) AgentConfig(c provider.RunnerCredential) map[string]string {
	return map[string]string{"jobvm-forge-url": "https://forge.example", "jobvm-runner-token": c.Secret}
}

func (f *memForge) Cleanup(_ context.Context, _ provider.ForgeTarget, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.runners, name)
	return nil
}

func (f *memForge) Runner(_ context.Context, _ provider.ForgeTarget, name string) (*provider.RunnerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.runners[name] {
		return nil, nil
	}
	return &provider.RunnerInfo{ID: 1, Name: name}, nil
}

func (f *memForge) RemoveRunner(_ context.Context, _ provider.ForgeTarget, _ int64) error {
	return nil
}

func (f *memForge) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runners[name]
}

func TestRunMemForge(t *testing.T) {
	f := &memForge{runners: map[string]bool{}}
	secret := []byte("s3")
	job := []byte(`{"Action":"queued","JobID":7,"Owner":"group","Repo":"proj","Labels":["jobvm/cpu=2"]}`)
	other := []byte(`{}`)
	hdr := func(kind string, body []byte) http.Header {
		return http.Header{"Kind": {kind}, "Sig": {sig(secret, body)}}
	}
	Run(t, Harness{
		Forge:        f,
		Secret:       secret,
		JobWebhook:   Webhook{Header: hdr("job", job), Body: job},
		Want:         provider.JobEvent{Action: "queued", JobID: 7, Owner: "group", Repo: "proj", Labels: []string{"jobvm/cpu=2"}},
		OtherWebhook: Webhook{Header: hdr("ping", other), Body: other},
		Request:      provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "group", Repo: "proj"}, Name: "jobvm-mem-1", Labels: []string{"jobvm/cpu=2"}},
		Scope:        provider.ScopeLabelSet,
		Registered:   f.has,
	})
}
