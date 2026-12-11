// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

// The check gitlab.retry-user (TM-8): with spot_retry on, a PASS for a
// bot token user and a WARN for a person. The result has no token text.
func TestGitLabRetryUserCheck(t *testing.T) {
	if StageOf("gitlab.retry-user") != GitHub {
		t.Errorf("stage %s, want github", StageOf("gitlab.retry-user"))
	}
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Token = "glpat-good-secret"
	fake.Projects["acme/web"] = 1
	run := func(gl *provider.GitLabInstall) provider.Result {
		r := glRun(t, glChecks(t, fake, gl), "gitlab.retry-user")
		if b, _ := json.Marshal(r); strings.Contains(string(b), "glpat-") {
			t.Errorf("the result has the token: %s", b)
		}
		return r
	}
	gl := func(spot bool) *provider.GitLabInstall {
		return &provider.GitLabInstall{Projects: []string{"acme/web"}, Token: glToken("glpat-good-secret"), SpotRetry: spot}
	}
	if r := glRun(t, &GitLabChecks{Install: &provider.Install{}}, "gitlab.retry-user"); r.Status != provider.Skip {
		t.Errorf("GitLab off: %+v", r)
	}
	if r := run(gl(false)); r.Status != provider.Skip || !strings.Contains(r.Reason, "spot_retry is off") {
		t.Errorf("spot_retry off: %+v", r)
	}
	if n := fake.Count("GET /user"); n != 0 {
		t.Errorf("%d reads of GET /user with spot_retry off, want 0", n)
	}

	// A person: WARN with a next step.
	fake.Mu.Lock()
	fake.TokenUser = "alice"
	fake.Mu.Unlock()
	r := run(gl(true))
	if r.Status != provider.Warn || !strings.Contains(r.Reason, "alice") || !strings.Contains(r.Fix, "access token") ||
		!strings.Contains(strings.Join(r.Details, "\n"), "bot false") {
		t.Errorf("person: %+v", r)
	}

	// The bot user of a project or group access token: PASS.
	fake.Mu.Lock()
	fake.TokenUser, fake.TokenUserBot = "project_1_bot_abc", true
	fake.Mu.Unlock()
	if r := run(gl(true)); r.Status != provider.Pass || !strings.Contains(r.Reason, "bot user") {
		t.Errorf("bot: %+v", r)
	}
	if n := fake.Count("GET /user"); n != 2 {
		t.Errorf("%d reads of GET /user, want 2", n)
	}

	// A refused token: FAIL, and no token text.
	bad := gl(true)
	bad.Token = glToken("glpat-wrong-secret")
	if r := run(bad); r.Status != provider.Fail || strings.Contains(r.Reason+r.Fix+strings.Join(r.Details, ""), "wrong-secret") {
		t.Errorf("refused: %+v", r)
	}
}
