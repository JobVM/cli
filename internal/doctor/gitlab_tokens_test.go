// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

func TestGitLabNewChecksStage(t *testing.T) {
	for _, id := range []string{"gitlab.protected", "gitlab.tokens"} {
		if StageOf(id) != GitHub {
			t.Errorf("%s: stage %s, want github", id, StageOf(id))
		}
	}
}

func TestGitLabProtectedCheck(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	if r := glRun(t, &GitLabChecks{Install: &provider.Install{}}, "gitlab.protected"); r.Status != provider.Skip {
		t.Errorf("off: %+v", r)
	}
	gl := &provider.GitLabInstall{Projects: []string{"acme/web"}}
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.protected"); r.Status != provider.Pass {
		t.Errorf("protected: %+v", r)
	}
	gl.Unprotected = true
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.protected"); r.Status != provider.Warn || !strings.Contains(r.Fix, "ci_allow_fork_pipelines_to_run_in_parent_project") {
		t.Errorf("unprotected: %+v", r)
	}
}

func TestGitLabTokensCheck(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Token = "glpat-doctor-secret"
	fake.Groups["acme"] = 9
	fake.Projects["acme/web"] = 380
	fake.Projects["tools/cli"] = 500
	sec := gitlabtest.NewSecrets()
	gl := &provider.GitLabInstall{Projects: []string{"tools/cli"}, Groups: []string{"acme"}, Token: glToken("glpat-doctor-secret"),
		Install: "jobvm", TokenSecretPrefix: "jobvm-gitlab-runner-", TokenSecretHasValue: sec.HasValue}

	// No runner yet.
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.tokens"); r.Status != provider.Warn || !strings.Contains(r.Fix, "jobvm setup gitlab") {
		t.Errorf("no runner: %+v", r)
	}
	// Two runners with their secrets, made as the controller makes them.
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL(), Token: "glpat-doctor-secret"},
		Tokens: &gitlab.SecretTokens{Store: sec, Prefix: gl.TokenSecretPrefix}}
	for _, target := range []provider.ForgeTarget{{Owner: "acme"}, {Owner: "tools", Repo: "cli"}} {
		if _, err := f.RunnerCredential(context.Background(), provider.CredentialRequest{Target: target,
			Name: gitlab.RunnerName("jobvm", "jobvm/cpu=2"), Labels: []string{"jobvm/cpu=2"}}); err != nil {
			t.Fatal(err)
		}
	}
	r := glRun(t, glChecks(t, fake, gl), "gitlab.tokens")
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "2 JobVM runners") {
		t.Errorf("pass: %+v", r)
	}
	// A runner of another tool is not counted; a lost secret fails.
	fake.Mu.Lock()
	fake.Runners[1] = &gitlabtest.Runner{ID: 1, Type: "group_type", OwnerID: 9, Description: "docker-runner"}
	fake.Mu.Unlock()
	for _, n := range sec.Names() {
		_ = sec.Delete(context.Background(), n)
		break
	}
	r = glRun(t, glChecks(t, fake, gl), "gitlab.tokens")
	if r.Status != provider.Fail || !strings.Contains(r.Reason, "1 of 2") {
		t.Errorf("lost secret: %+v", r)
	}
	// No token value and no API token in the result.
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "glrt-") || strings.Contains(string(b), "doctor-secret") {
		t.Errorf("a secret in the result: %s", b)
	}
	// No prefix: the tokens are in memory only.
	gl.TokenSecretPrefix = ""
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.tokens"); r.Status != provider.Warn {
		t.Errorf("no prefix: %+v", r)
	}
}
