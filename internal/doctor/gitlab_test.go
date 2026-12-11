// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

func glChecks(t *testing.T, fake *gitlabtest.Fake, gl *provider.GitLabInstall) *GitLabChecks {
	t.Helper()
	if gl != nil && gl.URL == "" {
		gl.URL = fake.URL()
	}
	return &GitLabChecks{Install: &provider.Install{ControllerURL: "https://ctl.example", GitLab: gl}}
}

func glRun(t *testing.T, g *GitLabChecks, id string) provider.Result {
	t.Helper()
	for _, c := range g.Checks() {
		if c.ID == id {
			return c.Run(context.Background())
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

func glToken(s string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return s, nil }
}

func TestGitLabChecksStage(t *testing.T) {
	for _, id := range []string{"gitlab.api", "gitlab.webhook"} {
		if StageOf(id) != GitHub {
			t.Errorf("%s: stage %s, want github", id, StageOf(id))
		}
	}
}

func TestGitLabChecksOff(t *testing.T) {
	g := &GitLabChecks{Install: &provider.Install{}}
	for _, id := range []string{"gitlab.api", "gitlab.webhook"} {
		if r := glRun(t, g, id); r.Status != provider.Skip {
			t.Errorf("%s off: %+v", id, r)
		}
	}
}

func TestGitLabAPICheck(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Token = "glpat-good-secret"
	fake.Projects["acme/web"] = 1
	fake.Groups["tools"] = 2

	gl := &provider.GitLabInstall{Projects: []string{"acme/web"}, Groups: []string{"tools"}, Token: glToken("glpat-good-secret"), WebhookSecret: true}
	r := glRun(t, glChecks(t, fake, gl), "gitlab.api")
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "19.1.0") {
		t.Errorf("pass: %+v", r)
	}

	// An old GitLab: no signing.
	fake.Version = "18.11.2-ee"
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.api"); r.Status != provider.Warn {
		t.Errorf("old GitLab: %+v", r)
	}
	fake.Version = "19.1.0"

	// A refused token. The result has no token text.
	bad := *gl
	bad.Token = glToken("glpat-wrong-secret")
	r = glRun(t, glChecks(t, fake, &bad), "gitlab.api")
	if r.Status != provider.Fail || strings.Contains(r.Reason+r.Fix+strings.Join(r.Details, ""), "wrong-secret") {
		t.Errorf("refused: %+v", r)
	}

	// A project that the token cannot read.
	miss := *gl
	miss.Projects = []string{"acme/web", "acme/gone"}
	if r := glRun(t, glChecks(t, fake, &miss), "gitlab.api"); r.Status != provider.Fail || !strings.Contains(strings.Join(r.Details, "\n"), "acme/gone") {
		t.Errorf("missing project: %+v", r)
	}

	// No secret access, an empty secret, a secret read error.
	none := *gl
	none.Token = nil
	if r := glRun(t, glChecks(t, fake, &none), "gitlab.api"); r.Status != provider.Skip {
		t.Errorf("no token func: %+v", r)
	}
	none.Token = glToken(" ")
	if r := glRun(t, glChecks(t, fake, &none), "gitlab.api"); r.Status != provider.Fail {
		t.Errorf("empty token: %+v", r)
	}
	none.Token = func(context.Context) (string, error) { return "", errors.New("denied") }
	if r := glRun(t, glChecks(t, fake, &none), "gitlab.api"); r.Status != provider.Fail {
		t.Errorf("read error: %+v", r)
	}
}

func TestGitLabWebhookCheck(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Projects["acme/web"] = 1
	fake.Projects["tools/cli"] = 3
	fake.Groups["tools"] = 2
	gl := &provider.GitLabInstall{Projects: []string{"acme/web", "tools/cli"}, Groups: []string{"tools"}, Token: glToken("t"), WebhookSecret: true}

	// No webhooks.
	r := glRun(t, glChecks(t, fake, gl), "gitlab.webhook")
	if r.Status != provider.Fail || !strings.Contains(r.Reason, "group tools") || !strings.Contains(r.Reason, "project acme/web") || strings.Contains(r.Reason, "tools/cli") {
		t.Errorf("none: %+v", r)
	}

	fake.Hooks["groups/2"] = []gitlab.Hook{{ID: 1, URL: "https://ctl.example/webhook/gitlab", JobEvents: true}}
	fake.Hooks["projects/1"] = []gitlab.Hook{{ID: 2, URL: "https://ctl.example/webhook/gitlab", JobEvents: false}}
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.webhook"); r.Status != provider.Fail || !strings.Contains(r.Reason, "acme/web") {
		t.Errorf("no job events: %+v", r)
	}
	fake.Hooks["projects/1"] = []gitlab.Hook{{ID: 2, URL: "https://ctl.example/webhook/gitlab/", JobEvents: true}}
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.webhook"); r.Status != provider.Pass {
		t.Errorf("both: %+v", r)
	}
	fake.Hooks["projects/1"][0].AlertStatus = "temporarily_disabled"
	if r := glRun(t, glChecks(t, fake, gl), "gitlab.webhook"); r.Status != provider.Warn {
		t.Errorf("disabled: %+v", r)
	}

	// No signing token: poll only.
	nos := *gl
	nos.WebhookSecret = false
	if r := glRun(t, glChecks(t, fake, &nos), "gitlab.webhook"); r.Status != provider.Warn || !strings.Contains(r.Reason, "poll") {
		t.Errorf("no secret: %+v", r)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"19.1.0": true, "19.0.3-ee": false, "20.0.0": true, "18.11.0": false, "19.10.1": true} {
		if got, ok := versionAtLeast(v, signingMin); !ok || got != want {
			t.Errorf("%s: %v %v", v, got, ok)
		}
	}
	if _, ok := versionAtLeast("x", signingMin); ok {
		t.Error("a bad version is known")
	}
}
