// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package forgetest is the contract test of the forge port
// (provider.Forge). Each forge adapter (GitHub today; GitLab later, see
// the design notes) runs Run with a fake of its API.
// The test checks the rules that the server relies on. It checks no rule
// of one forge.
package forgetest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// Webhook is one signed webhook request.
type Webhook struct {
	Header http.Header
	Body   []byte
}

// Harness is the adapter under test and its fixtures.
type Harness struct {
	Forge provider.Forge
	// Secret is the webhook secret that signed JobWebhook and OtherWebhook.
	Secret []byte
	// JobWebhook is a signed webhook of a job that waits for a runner.
	JobWebhook Webhook
	// Want is the event that JobWebhook gives. The test compares Action,
	// JobID, Owner, Repo and Labels.
	Want provider.JobEvent
	// OtherWebhook is a signed webhook that is not a job event (a ping).
	OtherWebhook Webhook
	// Request asks for the credential of one runner. Its Name must be new.
	Request provider.CredentialRequest
	// Scope is the scope that the credential of this forge has.
	Scope provider.CredentialScope
	// Registered tells whether the fake forge has a runner with this name.
	// Nil: the test does not look at the fake after Cleanup.
	Registered func(name string) bool
	// Fetched tells that the agent fetches the secret from the controller
	// at boot (GitLab, the one-time fetch). Then no AgentConfig value may
	// have the secret. False: one value must give the secret to the agent.
	Fetched bool
	// Fail makes the fake forge answer each request with this HTTP status.
	// 0 ends it. Nil: the test does not check API errors.
	Fail func(status int)
	// FailDelete is Fail for the delete of a runner only. It is necessary
	// when Fail is set: Fail stops Cleanup at the list call, before the
	// delete.
	FailDelete func(status int)
}

// MetadataPrefix is the prefix of each metadata key of AgentConfig (the VM
// contract of the design notes).
const MetadataPrefix = "jobvm-"

// Run runs the contract test as subtests of t.
func Run(t *testing.T, h Harness) {
	t.Helper()
	if h.Forge == nil {
		t.Fatal("forgetest: Harness.Forge is nil")
	}
	t.Run("webhook", func(t *testing.T) { webhook(t, h) })
	t.Run("duplicate webhook", func(t *testing.T) { duplicateWebhook(t, h) })
	if h.Fail != nil {
		t.Run("api errors", func(t *testing.T) { apiErrors(t, h) })
	}
	t.Run("credential", func(t *testing.T) { credential(t, h) })
	if pf, ok := h.Forge.(provider.PoolForge); ok {
		t.Run("pool", func(t *testing.T) { poolMetadata(t, h, pf) })
	}
}

func webhook(t *testing.T, h Harness) {
	f := h.Forge
	ev, err := f.ParseWebhook(h.JobWebhook.Header, h.JobWebhook.Body, h.Secret)
	if err != nil {
		t.Fatalf("job webhook: %v", err)
	}
	if ev == nil {
		t.Fatal("job webhook: nil event and no error")
	}
	w := h.Want
	if ev.Action != w.Action || ev.JobID != w.JobID || ev.Owner != w.Owner || ev.Repo != w.Repo || !slices.Equal(ev.Labels, w.Labels) {
		t.Errorf("job webhook: event %+v, want action %q job %d %s/%s labels %q", *ev, w.Action, w.JobID, w.Owner, w.Repo, w.Labels)
	}

	// The signature must cover the body. A forge mode that only compares a
	// shared token (GitLab X-Gitlab-Token) fails here, on purpose.
	bad := []struct {
		name   string
		body   []byte
		secret []byte
	}{
		{"wrong secret", h.JobWebhook.Body, append(slices.Clone(h.Secret), 'x')},
		{"empty secret", h.JobWebhook.Body, nil},
		{"changed body", append(slices.Clone(h.JobWebhook.Body), ' '), h.Secret},
	}
	for _, b := range bad {
		if ev, err := f.ParseWebhook(h.JobWebhook.Header, b.body, b.secret); !errors.Is(err, provider.ErrBadSignature) || ev != nil {
			t.Errorf("%s: event %v, error %v; want ErrBadSignature", b.name, ev, err)
		}
	}
	if ev, err := f.ParseWebhook(http.Header{}, h.JobWebhook.Body, h.Secret); !errors.Is(err, provider.ErrBadSignature) || ev != nil {
		t.Errorf("no headers: event %v, error %v; want ErrBadSignature", ev, err)
	}

	if ev, err := f.ParseWebhook(h.OtherWebhook.Header, h.OtherWebhook.Body, h.Secret); !errors.Is(err, provider.ErrNotJobEvent) || ev != nil {
		t.Errorf("other webhook: event %v, error %v; want ErrNotJobEvent", ev, err)
	}
}

// duplicateWebhook: a forge can send one webhook two times. ParseWebhook
// keeps no state, so both give the same event. The server drops the second
// one.
func duplicateWebhook(t *testing.T, h Harness) {
	var evs []provider.JobEvent
	for range 2 {
		ev, err := h.Forge.ParseWebhook(h.JobWebhook.Header, h.JobWebhook.Body, h.Secret)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, *ev)
	}
	if !reflect.DeepEqual(evs[0], evs[1]) {
		t.Errorf("two events of one webhook differ: %+v and %+v", evs[0], evs[1])
	}
}

// apiErrors: a refusal, a rate limit or a server error is an error. It is
// never a credential, a missing runner or a done cleanup: the caller would
// delete a VM or leave a registration.
func apiErrors(t *testing.T, h Harness) {
	f, ctx, r := h.Forge, context.Background(), h.Request
	defer h.Fail(0)
	for _, status := range []int{401, 403, 429, 500, 503} {
		h.Fail(status)
		if c, err := f.RunnerCredential(ctx, r); err == nil || c != nil {
			t.Errorf("status %d: RunnerCredential gives %v, error %v", status, c, err)
		}
		if got, err := f.Runner(ctx, r.Target, r.Name); err == nil || got != nil {
			t.Errorf("status %d: Runner gives %+v, error %v", status, got, err)
		}
		if err := f.Cleanup(ctx, r.Target, r.Name); err == nil {
			t.Errorf("status %d: Cleanup gives no error", status)
		}
	}
	h.Fail(0)
	if h.FailDelete == nil {
		t.Fatal("forgetest: Harness.FailDelete is nil")
	}
	defer h.FailDelete(0)
	if _, err := f.RunnerCredential(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{401, 403, 429, 500, 503} {
		h.FailDelete(status)
		if err := f.Cleanup(ctx, r.Target, r.Name); err == nil {
			t.Errorf("status %d of the runner delete: Cleanup gives no error", status)
		}
	}
	h.FailDelete(0)
	if err := f.Cleanup(ctx, r.Target, r.Name); err != nil {
		t.Errorf("cleanup after the failures: %v", err)
	}
}

func credential(t *testing.T, h Harness) {
	f, ctx, r := h.Forge, context.Background(), h.Request
	c, err := f.RunnerCredential(ctx, r)
	if err != nil {
		t.Fatalf("RunnerCredential: %v", err)
	}
	if c == nil {
		t.Fatal("RunnerCredential: nil credential and no error")
	}
	if c.Name != r.Name || c.Scope != h.Scope || c.Secret == "" {
		t.Errorf("credential name %q scope %q secret set %v; want %q %q true", c.Name, c.Scope, c.Secret != "", r.Name, h.Scope)
	}
	if h.Registered != nil && !h.Registered(r.Name) {
		t.Errorf("no runner %q on the forge after RunnerCredential", r.Name)
	}

	// The secret must not go into a log line or an error text.
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("credential", "c", *c, "p", c)
	for _, s := range []string{fmt.Sprint(*c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", *c), fmt.Sprintf("%v", c), logged.String()} {
		if strings.Contains(s, c.Secret) {
			t.Errorf("the credential secret is in the text %q", s)
		}
	}

	md := f.AgentConfig(*c)
	if len(md) == 0 {
		t.Fatal("AgentConfig: no metadata")
	}
	found := false
	for k, v := range md {
		if !strings.HasPrefix(k, MetadataPrefix) {
			t.Errorf("AgentConfig: key %q has no prefix %q", k, MetadataPrefix)
		}
		found = found || strings.Contains(v, c.Secret)
	}
	switch {
	case h.Fetched && found:
		t.Error("AgentConfig: a metadata value has the secret, but the agent fetches it")
	case !h.Fetched && !found:
		t.Error("AgentConfig: no metadata value gives the secret to the agent")
	}

	// Runner finds a registration by name. A name that the forge never had
	// gives nil and no error.
	if h.Registered != nil && h.Registered(r.Name) {
		if got, err := f.Runner(ctx, r.Target, r.Name); err != nil || got == nil || got.Name != r.Name || got.ID == 0 {
			t.Errorf("Runner(%q) of a registered runner: %+v, %v", r.Name, got, err)
		}
	}
	if got, err := f.Runner(ctx, r.Target, r.Name+"-missing"); err != nil || got != nil {
		t.Errorf("Runner of a missing name: %+v, %v; want nil and no error", got, err)
	}

	// Cleanup of a warm pool VM name that differs from r.Name leaves the
	// runner registration alone (a ScopeLabelSet runner is shared across VMs).
	const poolVM = "jobvm-p-pool-010203"
	if r.Name != poolVM {
		if err := f.Cleanup(ctx, r.Target, poolVM); err != nil {
			t.Errorf("Cleanup of a pool VM name: %v", err)
		}
		if h.Registered != nil && !h.Registered(r.Name) {
			t.Errorf("runner %q disappeared after Cleanup(%q)", r.Name, poolVM)
		}
	}

	// Cleanup removes the runner. A second Cleanup, and a Cleanup of a
	// name that the forge never had, are not errors.
	for i := range 2 {
		if err := f.Cleanup(ctx, r.Target, r.Name); err != nil {
			t.Errorf("Cleanup %d: %v", i+1, err)
		}
	}
	if h.Registered != nil && h.Registered(r.Name) {
		t.Errorf("runner %q is still on the forge after Cleanup", r.Name)
	}
	if got, err := f.Runner(ctx, r.Target, r.Name); err != nil || got != nil {
		t.Errorf("Runner after Cleanup: %+v, %v; want nil and no error", got, err)
	}
	if err := f.Cleanup(ctx, r.Target, r.Name+"-missing"); err != nil {
		t.Errorf("Cleanup of a missing runner: %v", err)
	}
}

func poolMetadata(t *testing.T, h Harness, pf provider.PoolForge) {
	base := map[string]string{
		"startup-script":           "#!/bin/bash",
		"jobvm-agent-gz":           "H4sIAAAA",
		"jobvm-pool":               "fleet-small",
		"jobvm-http-proxy":         "http://10.0.0.1:3128",
		"jobvm-disk":               "hyperdisk-balanced",
		"jobvm-isolation":          "standard",
		"jobvm-jit-config":         "secret-jit",
		"jobvm-runner-token":       "secret-token",
		"jobvm-runner-token-fetch": "secret-nonce",
		"jobvm-cache-bucket":       "gh-cache",
		"jobvm-docker-cache":       "true",
		"jobvm-labels":             "jobvm/cpu=2",
	}
	md := pf.PoolMetadata(base)
	for _, k := range []string{"startup-script", "jobvm-agent-gz", "jobvm-pool", "jobvm-http-proxy", "jobvm-disk"} {
		if md[k] != base[k] {
			t.Errorf("PoolMetadata: %s = %q, want %q", k, md[k], base[k])
		}
	}
	for _, k := range []string{"jobvm-jit-config", "jobvm-runner-token", "jobvm-runner-token-fetch",
		"jobvm-cache-bucket", "jobvm-docker-cache", "jobvm-labels"} {
		if v, ok := md[k]; ok {
			t.Errorf("PoolMetadata: %s = %q, want absent", k, v)
		}
	}
	for k, v := range md {
		if _, existed := base[k]; !existed && !strings.HasPrefix(k, MetadataPrefix) {
			t.Errorf("PoolMetadata: added key %q has no prefix %q", k, MetadataPrefix)
		}
		for _, secret := range []string{"secret-jit", "secret-token", "secret-nonce"} {
			if strings.Contains(v, secret) {
				t.Errorf("PoolMetadata: %s contains a secret", k)
			}
		}
	}
	if h.Scope == provider.ScopeLabelSet && md["jobvm-isolation"] != "strict" {
		t.Errorf("PoolMetadata: jobvm-isolation = %q, want strict for labelset scope", md["jobvm-isolation"])
	}
	if base["jobvm-isolation"] != "standard" || base["jobvm-jit-config"] != "secret-jit" {
		t.Error("PoolMetadata changed the base map")
	}
}
