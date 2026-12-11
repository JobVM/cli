// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

func TestSecretTokens(t *testing.T) {
	ctx := context.Background()
	sec := gitlabtest.NewSecrets()
	st := &gitlab.SecretTokens{Store: sec, Prefix: "jobvm-gitlab-runner-", Labels: map[string]string{"jobvm-install": "jobvm"}}
	key := gitlab.StoreKey("jobvm-jobvm-abc", gitlab.GroupRunner, "acme")
	if _, _, ok, err := st.Get(ctx, key); ok || err != nil {
		t.Fatalf("empty store: %v %v", ok, err)
	}
	if err := st.Put(ctx, key, 7, "glrt-one"); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, key, 7, "glrt-two"); err != nil {
		t.Fatal(err) // the secret exists: a new value
	}
	id := gitlab.TokenSecretID("jobvm-gitlab-runner-", key)
	if !strings.HasPrefix(id, "jobvm-gitlab-runner-") || len(id) != len("jobvm-gitlab-runner-")+24 || !gitlab.ValidSecretPrefix(id) {
		t.Errorf("secret ID %q", id)
	}
	if sec.Versions(id) != 2 || sec.Labels(id)["jobvm-kind"] != gitlab.TokenLabelKind || sec.Labels(id)["jobvm-install"] != "jobvm" {
		t.Errorf("versions %d, labels %v", sec.Versions(id), sec.Labels(id))
	}
	rid, tok, ok, err := st.Get(ctx, key)
	if err != nil || !ok || rid != 7 || tok != "glrt-two" {
		t.Errorf("get: %d %v %v", rid, ok, err)
	}
	// Another key has another secret.
	if gitlab.TokenSecretID("p-", key) == gitlab.TokenSecretID("p-", gitlab.StoreKey("jobvm-jobvm-abc", gitlab.ProjectRunner, "acme/web")) {
		t.Error("two targets share a secret")
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := st.Get(ctx, key); ok {
		t.Error("the token is still there after Delete")
	}
}

func TestSecretTokensBadValueHasNoToken(t *testing.T) {
	ctx := context.Background()
	sec := gitlabtest.NewSecrets()
	st := &gitlab.SecretTokens{Store: sec, Prefix: "p-"}
	key := "k"
	id := gitlab.TokenSecretID("p-", key)
	_ = sec.Create(ctx, id, nil)
	_ = sec.Write(ctx, id, []byte("glrt-secret-value-not-json"))
	_, _, _, err := st.Get(ctx, key)
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Errorf("err %v", err)
	}
	// A value of another key is refused.
	_ = sec.Write(ctx, id, []byte(`{"key":"other","runner_id":1,"token":"glrt-secret-value"}`))
	if _, _, _, err := st.Get(ctx, key); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Errorf("other key: %v", err)
	}
}

// TestForgeWithSecretTokens: the credential comes from the secret store;
// a new process (a new Forge) uses the stored token with no reset. The
// token is not in the text forms of the error or the log.
func TestForgeWithSecretTokens(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Projects["acme/web"] = 380
	ctx := context.Background()
	sec := gitlabtest.NewSecrets()
	mk := func() *gitlab.Forge {
		return &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: &gitlab.SecretTokens{Store: sec, Prefix: "jobvm-gitlab-runner-"}}
	}
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme", Repo: "web"}, Name: "jobvm-jobvm-1", Labels: []string{"jobvm/cpu=2"}}
	c1, err := mk().RunnerCredential(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := mk().RunnerCredential(ctx, req)
	if err != nil || c2.Secret != c1.Secret || fake.Count("POST /runners/:id/reset_authentication_token") != 0 {
		t.Errorf("new process: %v, resets %d", err, fake.Count("POST /runners/:id/reset_authentication_token"))
	}
	var b strings.Builder
	slog.New(slog.NewTextHandler(&b, nil)).Info("x", "cred", c1)
	if s := fmt.Sprintf("%v %+v %#v", c1, c1, c1) + b.String(); strings.Contains(s, c1.Secret) {
		t.Errorf("the token is in %q", s)
	}
}

func TestEnsureRunner(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Groups["acme"] = 9
	ctx := context.Background()
	sec := gitlabtest.NewSecrets()
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: &gitlab.SecretTokens{Store: sec, Prefix: "p-"}}
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme"}, Name: "jobvm-jobvm-2", Labels: []string{"jobvm/cpu=2"}}
	for i, want := range []string{gitlab.RunnerCreated, gitlab.RunnerOK} {
		if act, err := f.EnsureRunner(ctx, req); err != nil || act != want {
			t.Fatalf("call %d: %q %v, want %q", i, act, err, want)
		}
	}
	// The runner was deleted in GitLab: the stored token is old.
	fake.Mu.Lock()
	for id := range fake.Runners {
		delete(fake.Runners, id)
	}
	fake.Mu.Unlock()
	if act, err := f.EnsureRunner(ctx, req); err != nil || act != gitlab.RunnerCreated {
		t.Errorf("deleted runner: %q %v", act, err)
	}
	// The token was lost: a reset.
	_ = sec.Delete(ctx, gitlab.TokenSecretID("p-", gitlab.StoreKey(req.Name, gitlab.GroupRunner, "acme")))
	if act, err := f.EnsureRunner(ctx, req); err != nil || act != gitlab.RunnerReset {
		t.Errorf("lost token: %q %v", act, err)
	}
}
