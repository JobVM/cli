// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
)

const webCI = `
include:
  - local: ci/more.yml
default:
  image: alpine
build:
  tags: [jobvm/cpu=4]
  script: make
test:
  tags: [jobvm/cpu=4, docker]
  script: make test
staging:
  tags: [jobvm/cpu=2/env=staging]
  script: deploy
vars:
  tags: [jobvm/cpu=2, $EXTRA]
  script: x
other:
  tags: [saas-linux-small-amd64]
  script: y
`

const cliCI = `
release:
  tags:
    - jobvm/cpu=8/ram=32
  script: make release
`

// setupFake has the group acme with two projects, and the project
// tools/cli outside the groups.
func setupFake(t *testing.T) (*gitlabtest.Fake, *gitlab.Setup) {
	fake := gitlabtest.New()
	t.Cleanup(fake.Close)
	fake.Groups["acme"] = 9
	fake.Projects["acme/web"] = 380
	fake.Projects["acme/sub/api"] = 381
	fake.Projects["tools/cli"] = 500
	fake.Files["acme/web"] = map[string]string{".gitlab-ci.yml": webCI}
	fake.Files["tools/cli"] = map[string]string{".gitlab-ci.yml": cliCI}
	cfg, err := gitlab.ParseConfig(`{"groups":["acme"],"projects":["500"],"token_secret_prefix":"jobvm-gitlab-runner-"}`)
	if err != nil {
		t.Fatal(err)
	}
	env := func(tag string) bool {
		s, err := labels.Parse([]string{tag})
		return err == nil && (s.Env == "" || s.Env == "production")
	}
	return fake, &gitlab.Setup{Client: &gitlab.Client{BaseURL: fake.URL()}, Cfg: cfg, EnvMatch: env}
}

func TestSetupScan(t *testing.T) {
	_, s := setupFake(t)
	res, err := s.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Projects, []string{"tools/cli", "acme/web", "acme/sub/api"}) || res.More {
		t.Errorf("projects %v more %v", res.Projects, res.More)
	}
	if !slices.Equal(res.Tags["jobvm/cpu=4"], []string{"acme/web"}) || !slices.Equal(res.Tags["jobvm/cpu=8/ram=32"], []string{"tools/cli"}) || len(res.Tags) != 2 {
		t.Errorf("tags %v", res.Tags)
	}
	all := strings.Join(res.Problems, "\n")
	for _, want := range []string{"include:", "job test: more_tags", "job vars: a tag with a variable"} {
		if !strings.Contains(all, want) {
			t.Errorf("problems %q: no %q", all, want)
		}
	}
	if strings.Contains(all, "staging") {
		t.Errorf("a tag of another env is a problem: %q", all)
	}
	// The limit.
	s.MaxProjects = 2
	res, _ = s.Scan(context.Background())
	if len(res.Projects) != 2 || !res.More {
		t.Errorf("limit: %v %v", res.Projects, res.More)
	}
}

func TestSetupPlanAndEnsure(t *testing.T) {
	fake, s := setupFake(t)
	ctx := context.Background()
	sec := gitlabtest.NewSecrets()
	s.HasToken = func(ctx context.Context, key string) (bool, error) {
		return sec.HasValue(ctx, gitlab.TokenSecretID(s.Cfg.TokenSecretPrefix, key))
	}
	scan, err := s.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.Plan(ctx, []string{"jobvm/cpu=2"}, scan)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range plan {
		got = append(got, p.Action+" "+p.Tag+" "+p.Target.String())
		if p.Secret == "" || p.Runner != gitlab.RunnerName("jobvm", p.Tag) {
			t.Errorf("item %+v", p)
		}
	}
	want := []string{
		"create jobvm/cpu=2 group acme", "create jobvm/cpu=2 project tools/cli",
		"create jobvm/cpu=4 group acme", "create jobvm/cpu=8/ram=32 project tools/cli",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("plan\n%v\nwant\n%v", got, want)
	}
	// Apply as the controller does (server/gitlab_setup.go).
	f := &gitlab.Forge{Client: s.Client, Tokens: &gitlab.SecretTokens{Store: sec, Prefix: s.Cfg.TokenSecretPrefix}}
	for _, p := range plan {
		if _, err := f.EnsureRunner(ctx, provider.CredentialRequest{Target: p.Target.Forge(), Name: p.Runner, Labels: []string{p.Tag}}); err != nil {
			t.Fatal(err)
		}
	}
	if fake.Count("POST /user/runners") != 4 || len(sec.Names()) != 4 {
		t.Errorf("creates %d, secrets %d", fake.Count("POST /user/runners"), len(sec.Names()))
	}
	plan, _ = s.Plan(ctx, []string{"jobvm/cpu=2"}, scan)
	for _, p := range plan {
		if p.Pending() {
			t.Errorf("after apply: %+v", p)
		}
	}
	// A lost secret: reset.
	_ = sec.Delete(ctx, plan[0].Secret)
	plan, _ = s.Plan(ctx, nil, scan)
	if plan[0].Action != gitlab.PlanOK || len(plan) != 2 {
		t.Errorf("scan only: %+v", plan)
	}
	plan, _ = s.Plan(ctx, []string{"jobvm/cpu=2"}, nil)
	if plan[0].Action != gitlab.PlanReset {
		t.Errorf("lost secret: %+v", plan[0])
	}
	// Bad named tags.
	for _, bad := range []string{"docker", "jobvm/cpu=2/env=staging", "jobvm/nope=1"} {
		if _, err := s.Plan(ctx, []string{bad}, nil); err == nil {
			t.Errorf("tag %q: no error", bad)
		}
	}
}
