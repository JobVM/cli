// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package forgetest is the contract test of the forge port
// (provider.Forge). Each forge adapter (GitHub today; GitLab later, see
// docs/design/gitlab-runners-2026-11.md) runs Run with a fake of its API.
// The test checks the rules that the server relies on. It checks no rule
// of one forge.
package forgetest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
}

// MetadataPrefix is the prefix of each metadata key of AgentConfig (the VM
// contract of docs/design/providers.md).
const MetadataPrefix = "jobvm-"

// Run runs the contract test as subtests of t.
func Run(t *testing.T, h Harness) {
	t.Helper()
	if h.Forge == nil {
		t.Fatal("forgetest: Harness.Forge is nil")
	}
	t.Run("webhook", func(t *testing.T) { webhook(t, h) })
	t.Run("credential", func(t *testing.T) { credential(t, h) })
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
	if err := f.Cleanup(ctx, r.Target, r.Name+"-missing"); err != nil {
		t.Errorf("Cleanup of a missing runner: %v", err)
	}
}
