// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

// The install-unique runner names and the migration from the earlier
// names (review 2026-11-28 afternoon, finding 9).

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

func TestTagRunnerName(t *testing.T) {
	a := &gitlab.Config{Install: "jobvm", InstallID: "1a2b3c4d"}
	b := &gitlab.Config{Install: "jobvm", InstallID: "9f8e7d6c"}
	old := &gitlab.Config{Install: "jobvm"}
	tag := "jobvm/cpu=2"
	if a.TagRunnerName(tag) == b.TagRunnerName(tag) {
		t.Errorf("two installs with the same name share the runner name %s", a.TagRunnerName(tag))
	}
	if got, want := a.TagRunnerName(tag), gitlab.RunnerName("jobvm-1a2b3c4d", tag); got != want || !strings.HasPrefix(got, "jobvm-jobvm-1a2b3c4d-") {
		t.Errorf("name %s, want %s", got, want)
	}
	if old.TagRunnerName(tag) != gitlab.RunnerName("jobvm", tag) || old.EarlierRunnerName(tag) != "" {
		t.Errorf("no install ID: %s, earlier %q", old.TagRunnerName(tag), old.EarlierRunnerName(tag))
	}
	if a.EarlierRunnerName(tag) != gitlab.RunnerName("jobvm", tag) {
		t.Errorf("earlier %s", a.EarlierRunnerName(tag))
	}
	for name, want := range map[string][2]bool{
		a.TagRunnerName(tag):           {false, true},
		a.EarlierRunnerName(tag):       {true, true},
		b.TagRunnerName(tag):           {false, false}, // the other install
		a.TagRunnerName("jobvm/cpu=4"): {false, false},
	} {
		if e, ok := a.OwnRunnerName(name, tag); e != want[0] || ok != want[1] {
			t.Errorf("own %s: earlier %v ok %v, want %v", name, e, ok, want)
		}
	}
	// The launch asks for the current name: the forge gets the earlier
	// name of it for the fallback.
	if e := a.EarlierRunnerOf(a.TagRunnerName(tag), []string{tag}); e != a.EarlierRunnerName(tag) {
		t.Errorf("earlier of the current name %q", e)
	}
	for _, name := range []string{"other", a.EarlierRunnerName(tag), b.TagRunnerName(tag)} {
		if e := a.EarlierRunnerOf(name, []string{tag}); e != "" {
			t.Errorf("earlier of %s: %q, want none", name, e)
		}
	}
	if e := old.EarlierRunnerOf(old.TagRunnerName(tag), []string{tag}); e != "" {
		t.Errorf("no install ID: earlier %q, want none", e)
	}
	for _, bad := range []string{"AB12", "a-b-c-d", "abc", strings.Repeat("a", 17)} {
		if _, err := gitlab.ParseConfig(`{"projects":["a/b"],"install_id":"` + bad + `"}`); err == nil {
			t.Errorf("install_id %q accepted", bad)
		}
	}
	c, err := gitlab.ParseConfig(`{"projects":["a/b"],"install_id":"1a2b3c4d"}`)
	if err != nil || c.InstallID != "1a2b3c4d" {
		t.Fatalf("parse: %v %+v", err, c)
	}
}

// RunnerTags: the tags of the JobVM runners of this install in the places
// of the setting (the doctor check gcp.gitlab-image, review 2026-11-28
// afternoon, finding 13). A runner of another install and a runner of
// another tool do not count. The read limit gives more.
func TestRunnerTags(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	e.runner(t, "jobvm/cpu=2", gitlab.ProjectRunner, "acme/web")
	e.runner(t, "jobvm/arch=arm64", gitlab.GroupRunner, "tools")
	e.runner(t, "jobvm/cpu=2", gitlab.GroupRunner, "tools")
	other := &gitlab.Config{Install: "jobvm", InstallID: "9f8e7d6c"}
	tg := gitlab.Target{Type: gitlab.ProjectRunner, Path: "acme/web"}
	if _, err := e.forge.EnsureRunner(ctx, provider.CredentialRequest{Target: tg.Forge(), Name: other.TagRunnerName("jobvm/cpu=8"), Labels: []string{"jobvm/cpu=8"}}); err != nil {
		t.Fatal(err)
	}
	s := &gitlab.Setup{Client: e.forge.Client, Cfg: e.cfg}
	tags, more, err := s.RunnerTags(ctx, 50)
	slices.Sort(tags)
	if err != nil || more || !slices.Equal(tags, []string{"jobvm/arch=arm64", "jobvm/cpu=2"}) {
		t.Errorf("tags %v more %v err %v", tags, more, err)
	}
	if _, more, err := s.RunnerTags(ctx, 1); err != nil || !more {
		t.Errorf("limit 1: more %v err %v", more, err)
	}
}

// Two installs with the same name and env in one GitLab group: the
// janitor of one install does not see the runner of the other install as
// its own, also in a place that its setting does not need.
func TestPruneOtherInstallSameName(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	e.cfg.InstallID = "1a2b3c4d"
	other := &gitlab.Config{Install: "jobvm", InstallID: "9f8e7d6c"}
	tag := "jobvm/cpu=2"
	// The other install has a runner in acme/old, a place that the
	// setting of this install does not need.
	tg := gitlab.Target{Type: gitlab.ProjectRunner, Path: "acme/old"}
	if _, err := e.forge.EnsureRunner(ctx, provider.CredentialRequest{Target: tg.Forge(), Name: other.TagRunnerName(tag), Labels: []string{tag}}); err != nil {
		t.Fatal(err)
	}
	plan, err := e.pruner().Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Kind == gitlab.PruneRunner {
			t.Errorf("the plan deletes the runner %s of the other install", it.Runner)
		}
	}
}

// The migration: a runner of the earlier name keeps its jobs (the launch
// uses its stored token) until jobvm setup gitlab makes the runner of the
// current name. The janitor then deletes the earlier runner in a place of
// the setting (PruneRenamed). An earlier name in a place that the setting
// does not need is not deleted: it can be the runner of another install.
func TestRunnerNameMigration(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	tag := "jobvm/cpu=2"
	web := gitlab.Target{Type: gitlab.ProjectRunner, Path: "acme/web"}
	// An earlier release (no install ID) made the runners.
	earlier := e.runner(t, tag, gitlab.ProjectRunner, "acme/web")
	e.runner(t, tag, gitlab.ProjectRunner, "acme/old") // a place that the setting does not need
	oldCred, err := e.forge.RunnerCredential(ctx, provider.CredentialRequest{Target: web.Forge(), Name: earlier, Labels: []string{tag}})
	if err != nil {
		t.Fatal(err)
	}

	// This release: the install ID.
	e.cfg.InstallID = "1a2b3c4d"
	e.forge.Earlier = e.cfg.EarlierRunnerOf
	current := e.cfg.TagRunnerName(tag)
	created := len(e.fake.Runners)
	// The launch asks for the current name (TagRunnerName): it gets the
	// stored token of the earlier runner, and no runner is made.
	c, err := e.forge.RunnerCredential(ctx, provider.CredentialRequest{Target: web.Forge(), Name: current, Labels: []string{tag}})
	if err != nil || c.Name != earlier || c.Secret != oldCred.Secret || len(e.fake.Runners) != created {
		t.Fatalf("credential %+v %v, runners %d (was %d)", c, err, len(e.fake.Runners), created)
	}
	// The janitor keeps the earlier runner while it is the only runner.
	plan, err := e.pruner().Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(plan.Items, func(it gitlab.PruneItem) bool { return it.Runner == earlier }) {
		t.Fatalf("plan %v deletes the earlier runner before the current runner exists", kinds(plan))
	}

	// jobvm setup gitlab: the plan makes the current runner.
	items, err := (&gitlab.Setup{Client: e.forge.Client, Cfg: e.cfg}).Plan(ctx, []string{tag}, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(items, func(it gitlab.PlanItem) bool { return it.Target == web })
	if i < 0 || items[i].Runner != current || items[i].Action != gitlab.PlanCreate || !strings.Contains(items[i].Note, earlier) {
		t.Fatalf("setup plan %+v", items)
	}
	if _, err := e.forge.EnsureRunner(ctx, provider.CredentialRequest{Target: web.Forge(), Name: current, Labels: []string{tag}}); err != nil {
		t.Fatal(err)
	}
	c, err = e.forge.RunnerCredential(ctx, provider.CredentialRequest{Target: web.Forge(), Name: current, Labels: []string{tag}})
	if err != nil || c.Name != current || c.Secret == oldCred.Secret {
		t.Fatalf("credential after the setup %+v %v", c, err)
	}

	// The janitor deletes the earlier runner of acme/web, and not the
	// earlier runner of acme/old.
	plan, err = e.pruner().Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var renamed []gitlab.PruneItem
	for _, it := range plan.Items {
		if it.Kind == gitlab.PruneRunner {
			if it.Why != gitlab.PruneRenamed || it.Target != web || it.Runner != earlier {
				t.Errorf("runner item %+v", it)
			}
			renamed = append(renamed, it)
		}
	}
	if len(renamed) != 1 || !slices.ContainsFunc(plan.Notes, func(n string) bool { return strings.Contains(n, "earlier name") }) {
		t.Fatalf("plan %v notes %v", kinds(plan), plan.Notes)
	}
	if res, err := e.pruner().Apply(ctx, renamed[0]); err != nil || res != gitlab.PruneDeleted {
		t.Fatalf("apply %s %v", res, err)
	}
	list, err := e.forge.Client.Runners(ctx, web.Type, web.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Description != current {
		t.Errorf("runners of acme/web after the delete: %+v", list)
	}
}
