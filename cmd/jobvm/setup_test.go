// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

// setupInstall returns a fake GitLab with one group project that uses
// jobvm/cpu=4, a fake Secret Manager, and the install setting. Setup
// applies the request as the controller does (server/gitlab_setup.go).
func setupInstall(t *testing.T) (*gitlabtest.Fake, *gitlabtest.Secrets, *provider.GitLabInstall, *int) {
	fake := gitlabtest.New()
	t.Cleanup(fake.Close)
	fake.Token = "glpat-cli-secret"
	fake.Groups["acme"] = 9
	fake.Projects["acme/web"] = 380
	fake.Files["acme/web"] = map[string]string{".gitlab-ci.yml": "build:\n  tags: [jobvm/cpu=4]\n  script: make\n"}
	sec := gitlabtest.NewSecrets()
	calls := 0
	gl := &provider.GitLabInstall{URL: fake.URL(), Groups: []string{"acme"}, Install: "jobvm", TokenSecretPrefix: "jobvm-gitlab-runner-",
		Token:               func(context.Context) (string, error) { return "glpat-cli-secret", nil },
		TokenSecretHasValue: sec.HasValue}
	gl.Setup = func(ctx context.Context, body []byte) error {
		calls++
		var req gitlab.SetupRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return err
		}
		f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL(), Token: "glpat-cli-secret"},
			Tokens: &gitlab.SecretTokens{Store: sec, Prefix: gl.TokenSecretPrefix}}
		for _, it := range req.Items {
			cr := provider.CredentialRequest{Target: it.Target.Forge(), Name: gitlab.RunnerName("jobvm", it.Tag), Labels: []string{it.Tag}}
			op := f.EnsureRunner
			if req.Rotate {
				op = f.RotateToken
			}
			if _, err := op(ctx, cr); err != nil {
				return err
			}
		}
		return nil
	}
	return fake, sec, gl, &calls
}

func TestSetupGitLabPlanOnly(t *testing.T) {
	fake, sec, gl, calls := setupInstall(t)
	var out bytes.Buffer
	code, err := setupGitLab(context.Background(), gl, setupOptions{Tags: []string{"jobvm/cpu=2"}, Scan: true, Poll: time.Millisecond, Wait: time.Second}, &out)
	if err != nil || code != 0 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{"Scan: 1 projects read, 1 JobVM tags found", "create  jobvm/cpu=2  group acme", "create  jobvm/cpu=4  group acme", "acme/web", "--yes"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if *calls != 0 || fake.Count("POST /user/runners") != 0 || len(sec.Names()) != 0 {
		t.Errorf("a plan without --yes changed something: %d calls", *calls)
	}
}

func TestSetupGitLabApply(t *testing.T) {
	fake, sec, gl, calls := setupInstall(t)
	var out bytes.Buffer
	o := setupOptions{Tags: []string{"jobvm/cpu=2"}, Scan: true, Yes: true, Poll: time.Millisecond, Wait: time.Second}
	code, err := setupGitLab(context.Background(), gl, o, &out)
	if err != nil || code != 0 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	if *calls != 1 || fake.Count("POST /user/runners") != 2 || len(sec.Names()) != 2 || !strings.Contains(s, "Done:") {
		t.Errorf("calls %d creates %d secrets %d\n%s", *calls, fake.Count("POST /user/runners"), len(sec.Names()), s)
	}
	// No runner token and no API token in the output.
	for _, r := range []string{"glrt-", "glpat-cli-secret"} {
		if strings.Contains(s, r) {
			t.Errorf("%q in the output", r)
		}
	}
	// A second run has nothing to do and sends no task.
	out.Reset()
	o.JSON = true
	if code, err := setupGitLab(context.Background(), gl, o, &out); err != nil || code != 0 || *calls != 1 {
		t.Fatalf("second run: %d %v %d", code, err, *calls)
	}
	var rep setupReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || !rep.Done || rep.Applied || len(rep.Plan) != 2 {
		t.Errorf("json %+v %v", rep, err)
	}
	if strings.Contains(out.String(), "glrt-") {
		t.Error("a runner token in the JSON")
	}
}

func TestSetupGitLabTimeout(t *testing.T) {
	_, _, gl, _ := setupInstall(t)
	gl.Setup = func(context.Context, []byte) error { return nil } // the controller does nothing
	var out bytes.Buffer
	code, err := setupGitLab(context.Background(), gl, setupOptions{Scan: true, Yes: true, Poll: time.Millisecond, Wait: 20 * time.Millisecond}, &out)
	if code != 1 || err == nil {
		t.Errorf("%d %v", code, err)
	}
}

func TestSetupGitLabNoTags(t *testing.T) {
	_, _, gl, _ := setupInstall(t)
	var out bytes.Buffer
	if code, err := setupGitLab(context.Background(), gl, setupOptions{}, &out); code != 2 || err == nil {
		t.Errorf("no scan, no tags: %d %v", code, err)
	}
	if code, err := setupCmd(context.Background(), []string{"other"}, &out); code != 2 || err == nil {
		t.Errorf("setup other: %d %v", code, err)
	}
}

// --rotate sends all runners of the plan with rotate; the controller
// gives each one a new token.
func TestSetupGitLabRotate(t *testing.T) {
	fake, _, gl, calls := setupInstall(t)
	var out bytes.Buffer
	o := setupOptions{Scan: true, Yes: true, Poll: time.Millisecond, Wait: time.Second}
	if code, err := setupGitLab(context.Background(), gl, o, &out); err != nil || code != 0 {
		t.Fatalf("setup: %d %v\n%s", code, err, out.String())
	}
	old := fake.Runner(gitlab.RunnerName("jobvm", "jobvm/cpu=4"))
	// Without --yes: the plan only.
	out.Reset()
	o.Yes, o.Rotate = false, true
	if code, err := setupGitLab(context.Background(), gl, o, &out); err != nil || code != 0 || *calls != 1 || !strings.Contains(out.String(), "new token") {
		t.Fatalf("rotate plan: %d %v %d\n%s", code, err, *calls, out.String())
	}
	out.Reset()
	o.Yes = true
	if code, err := setupGitLab(context.Background(), gl, o, &out); err != nil || code != 0 || *calls != 2 {
		t.Fatalf("rotate: %d %v %d\n%s", code, err, *calls, out.String())
	}
	now := fake.Runner(gitlab.RunnerName("jobvm", "jobvm/cpu=4"))
	if now.Token == old.Token || now.ID != old.ID {
		t.Errorf("no new token: %+v, before %+v", now, old)
	}
	if strings.Contains(out.String(), "glrt-") {
		t.Error("a runner token in the output")
	}
}
