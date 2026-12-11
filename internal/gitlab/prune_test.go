// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

const prefix = "jobvm_gitlab-runner-"

// pruneEnv is a fake GitLab, a fake Secret Manager and the token index of
// one install "jobvm" with the group "tools" and the project "acme/web".
type pruneEnv struct {
	fake  *gitlabtest.Fake
	sec   *gitlabtest.Secrets
	idx   *gitlab.StateIndex
	forge *gitlab.Forge
	cfg   *gitlab.Config
}

func newPruneEnv(t *testing.T) *pruneEnv {
	t.Helper()
	fake := gitlabtest.New()
	t.Cleanup(fake.Close)
	fake.Projects["acme/web"] = 380
	fake.Projects["acme/old"] = 381
	fake.Projects["tools/cli"] = 382
	fake.Groups["tools"] = 90
	fake.Groups["gone"] = 91
	cfg, err := gitlab.ParseConfig(`{"url":"` + fake.URL() + `","projects":["acme/web","tools/cli"],"groups":["tools"],"token_secret_prefix":"` + prefix + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	sec := gitlabtest.NewSecrets()
	idx := &gitlab.StateIndex{State: &provider.MemState{}, Key: "gitlab/production/tokens"}
	forge := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: &gitlab.SecretTokens{Store: sec, Prefix: prefix}, Index: idx,
		Now: func() time.Time { return t0 }}
	return &pruneEnv{fake: fake, sec: sec, idx: idx, forge: forge, cfg: cfg}
}

// runner makes a tag set runner of the tag in the place, with its token
// in the store.
func (e *pruneEnv) runner(t *testing.T, tag string, typ gitlab.RunnerType, path string) string {
	t.Helper()
	tg := gitlab.Target{Type: typ, Path: path}
	name := gitlab.RunnerName("jobvm", tag)
	if _, err := e.forge.EnsureRunner(context.Background(), provider.CredentialRequest{Target: tg.Forge(), Name: name, Labels: []string{tag}}); err != nil {
		t.Fatal(err)
	}
	return name
}

func (e *pruneEnv) pruner() *gitlab.Pruner {
	return &gitlab.Pruner{Client: e.forge.Client, Cfg: e.cfg, Forge: e.forge, Index: e.idx,
		EnvMatch: func(tag string) bool { return !strings.Contains(tag, "env=") }}
}

func kinds(p *gitlab.PrunePlan) []string {
	var out []string
	for _, it := range p.Items {
		out = append(out, it.Kind+" "+it.Target.String()+" "+it.Why)
	}
	slices.Sort(out)
	return out
}

func TestPrunePlan(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	keepGroup := e.runner(t, "jobvm/cpu=2", gitlab.GroupRunner, "tools")
	e.runner(t, "jobvm/cpu=2", gitlab.ProjectRunner, "acme/web") // kept
	old := e.runner(t, "jobvm/cpu=4", gitlab.ProjectRunner, "acme/old")
	// A project runner of a project that is now in the group "tools": the
	// group runner serves it.
	inGroup := e.runner(t, "jobvm/cpu=8", gitlab.ProjectRunner, "tools/cli")
	e.runner(t, "jobvm/cpu=2", gitlab.GroupRunner, "gone")
	// Not runners of this install: the janitor never touches them.
	e.fake.Mu.Lock()
	e.fake.Runners[1] = &gitlabtest.Runner{ID: 1, Type: "project_type", OwnerID: 381, Description: "build-box", Tags: []string{"docker"}}
	e.fake.Runners[2] = &gitlabtest.Runner{ID: 2, Type: "project_type", OwnerID: 381, Description: gitlab.RunnerName("jobvm", "jobvm/cpu=4"), Tags: []string{"jobvm/cpu=16"}}
	e.fake.Runners[3] = &gitlabtest.Runner{ID: 3, Type: "project_type", OwnerID: 381, Description: gitlab.RunnerName("jobvm", "jobvm/env=dev/cpu=2"), Tags: []string{"jobvm/env=dev/cpu=2"}}
	e.fake.Runners[4] = &gitlabtest.Runner{ID: 4, Type: "project_type", OwnerID: 381, Description: gitlab.RunnerName("other", "jobvm/cpu=2"), Tags: []string{"jobvm/cpu=2"}}
	e.fake.Mu.Unlock()
	// A token secret whose runner was deleted in GitLab by hand.
	gone := e.runner(t, "jobvm/cpu=32", gitlab.ProjectRunner, "acme/web")
	e.fake.Mu.Lock()
	for id, r := range e.fake.Runners {
		if r.Description == gone {
			delete(e.fake.Runners, id)
		}
	}
	e.fake.Mu.Unlock()
	writes := e.fake.Count("POST /user/runners")

	plan, err := e.pruner().Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"runner group gone place_not_configured",
		"runner project acme/old place_not_configured",
		"runner project tools/cli place_not_configured",
		"secret project acme/web runner_gone",
	}
	if got := kinds(plan); !slices.Equal(got, want) {
		t.Errorf("plan %q, want %q", got, want)
	}
	if plan.Kept != 2 {
		t.Errorf("kept %d, want 2", plan.Kept)
	}
	for _, it := range plan.Items {
		if it.Runner == keepGroup && it.Target.Path == "tools" {
			t.Errorf("the group runner of a configured group is in the plan: %+v", it)
		}
		if it.Kind == gitlab.PruneRunner && (it.RunnerID == 1 || it.RunnerID == 2 || it.RunnerID == 3 || it.RunnerID == 4) {
			t.Errorf("a runner of another install or name is in the plan: %+v", it)
		}
		if !strings.HasPrefix(it.Secret, prefix) {
			t.Errorf("item %+v has no secret ID", it)
		}
	}
	// The plan changes nothing.
	if e.fake.Count("DELETE /runners/:id") != 0 || e.sec.Calls["Delete"] != 0 || e.fake.Count("POST /user/runners") != writes {
		t.Error("the plan wrote to GitLab or to the token store")
	}

	// Apply each item.
	for _, it := range plan.Items {
		res, err := e.pruner().Apply(ctx, it)
		if err != nil || res != gitlab.PruneDeleted {
			t.Errorf("apply %+v: %s %v", it, res, err)
		}
	}
	// Runner 2 has the name of old (but another tag): only it stays.
	if r := e.fake.Runner(old); r == nil || r.ID != 2 || e.fake.HasRunner(inGroup) {
		t.Error("a runner of the plan is still in GitLab")
	}
	for _, id := range []int64{1, 2, 3, 4} {
		if e.fake.Runners[id] == nil {
			t.Errorf("runner %d of another install was deleted", id)
		}
	}
	if !e.fake.HasRunner(keepGroup) {
		t.Error("the runner of a configured place was deleted")
	}
	// Only the token secrets of the kept runners stay.
	if n := len(e.sec.Names()); n != 2 {
		t.Errorf("%d token secrets after the prune, want 2: %v", n, e.sec.Names())
	}
	keys, _ := e.idx.All(ctx)
	if len(keys) != 2 {
		t.Errorf("%d index keys after the prune, want 2: %v", len(keys), keys)
	}
	plan, err = e.pruner().Plan(ctx)
	if err != nil || len(plan.Items) != 0 {
		t.Errorf("second plan %v %v, want empty", kinds(plan), err)
	}
}

// A secret item is not deleted when the runner is back (another instance
// made it after the plan).
func TestPruneSecretRunnerBack(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	name := e.runner(t, "jobvm/cpu=2", gitlab.ProjectRunner, "acme/web")
	var id int64
	e.fake.Mu.Lock()
	for rid, r := range e.fake.Runners {
		if r.Description == name {
			id = rid
			delete(e.fake.Runners, rid)
		}
	}
	e.fake.Mu.Unlock()
	plan, err := e.pruner().Plan(ctx)
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Kind != gitlab.PruneSecret {
		t.Fatalf("plan %v %v", kinds(plan), err)
	}
	e.fake.Mu.Lock()
	e.fake.Runners[id] = &gitlabtest.Runner{ID: id, Type: "project_type", OwnerID: 380, Description: name, Tags: []string{"jobvm/cpu=2"}}
	e.fake.Mu.Unlock()
	res, err := e.pruner().Apply(ctx, plan.Items[0])
	if err != nil || res != gitlab.PruneSkipped {
		t.Fatalf("apply: %s %v, want skipped", res, err)
	}
	if len(e.sec.Names()) != 1 {
		t.Error("the token secret of a runner that is back was deleted")
	}
}

// A lost lock stops each delete of the janitor (fencing).
func TestPruneFencing(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	old := e.runner(t, "jobvm/cpu=4", gitlab.ProjectRunner, "acme/old")
	e.forge.Lock = &testLocker{failAt: 1}
	plan, err := e.pruner().Plan(ctx)
	if err != nil || len(plan.Items) != 1 {
		t.Fatalf("plan %v %v", kinds(plan), err)
	}
	if _, err := e.pruner().Apply(ctx, plan.Items[0]); !errors.Is(err, gitlab.ErrLockLost) {
		t.Fatalf("apply err %v, want ErrLockLost", err)
	}
	if !e.fake.HasRunner(old) || len(e.sec.Names()) != 1 || e.fake.Count("DELETE /runners/:id") != 0 {
		t.Error("a holder with a lost lock deleted the runner or its token secret")
	}
}

// An API error of the runner list stops the plan: no delete when the
// janitor cannot see.
func TestPrunePlanAPIError(t *testing.T) {
	e := newPruneEnv(t)
	e.runner(t, "jobvm/cpu=4", gitlab.ProjectRunner, "acme/old")
	e.fake.FailRoute["GET /runners"] = 500
	if _, err := e.pruner().Plan(context.Background()); err == nil {
		t.Fatal("no error for a runner list error")
	}
}

func TestRotateToken(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	name := e.runner(t, "jobvm/cpu=2", gitlab.GroupRunner, "tools")
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "tools"}, Name: name, Labels: []string{"jobvm/cpu=2"}}
	before, err := e.forge.RunnerCredential(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	e.forge.Now = func() time.Time { return t0.Add(time.Hour) }
	act, err := e.forge.RotateToken(ctx, req)
	if err != nil || act != gitlab.RunnerReset {
		t.Fatalf("rotate: %s %v", act, err)
	}
	after, err := e.forge.RunnerCredential(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if after.Secret == before.Secret || after.RunnerID != before.RunnerID {
		t.Errorf("after the rotation: runner %d (was %d), the same token %v", after.RunnerID, before.RunnerID, after.Secret == before.Secret)
	}
	if r := e.fake.Runner(name); r == nil || r.Token != after.Secret {
		t.Error("the stored token is not the token of GitLab")
	}
	keys, _ := e.idx.All(ctx)
	if at := keys[gitlab.StoreKey(name, gitlab.GroupRunner, "tools")]; !at.Equal(t0.Add(time.Hour)) {
		t.Errorf("index time %v, want the rotation time", at)
	}
	// A lost lock: no reset, no store write.
	e.forge.Lock = &testLocker{failAt: 1}
	resets := e.fake.Count("POST /runners/:id/reset_authentication_token")
	if _, err := e.forge.RotateToken(ctx, req); !errors.Is(err, gitlab.ErrLockLost) {
		t.Fatalf("rotate with a lost lock: %v", err)
	}
	if e.fake.Count("POST /runners/:id/reset_authentication_token") != resets {
		t.Error("a holder with a lost lock reset the token")
	}
	// A missing runner is made.
	e.forge.Lock = nil
	newName := gitlab.RunnerName("jobvm", "jobvm/cpu=16")
	act, err = e.forge.RotateToken(ctx, provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "tools"}, Name: newName, Labels: []string{"jobvm/cpu=16"}})
	if err != nil || act != gitlab.RunnerCreated || !e.fake.HasRunner(newName) {
		t.Errorf("rotate of a missing runner: %s %v", act, err)
	}
}

func TestStateIndex(t *testing.T) {
	ctx := context.Background()
	x := &gitlab.StateIndex{State: &provider.MemState{}, Key: "k"}
	if m, err := x.All(ctx); err != nil || len(m) != 0 {
		t.Fatalf("empty index: %v %v", m, err)
	}
	k := gitlab.StoreKey("jobvm-jobvm-abc", gitlab.ProjectRunner, "acme/web")
	if err := x.Put(ctx, k, t0); err != nil {
		t.Fatal(err)
	}
	m, _ := x.All(ctx)
	if !m[k].Equal(t0) {
		t.Errorf("index %v", m)
	}
	name, tg, ok := gitlab.ParseStoreKey(k)
	if !ok || name != "jobvm-jobvm-abc" || tg != (gitlab.Target{Type: gitlab.ProjectRunner, Path: "acme/web"}) {
		t.Errorf("ParseStoreKey: %s %v %v", name, tg, ok)
	}
	if _, _, ok := gitlab.ParseStoreKey("a|instance_type|b"); ok {
		t.Error("ParseStoreKey accepts another runner type")
	}
	if err := x.Remove(ctx, k); err != nil {
		t.Fatal(err)
	}
	if m, _ := x.All(ctx); len(m) != 0 {
		t.Errorf("index after remove: %v", m)
	}
}

func TestParseConfigMaintain(t *testing.T) {
	c, err := gitlab.ParseConfig(`{"projects":["a/b"]}`)
	if err != nil || c.Prune != gitlab.PruneModeOff || c.Maintain() || c.SpotRetry {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = gitlab.ParseConfig(`{"projects":["a/b"],"prune":"plan","rotate_days":30,"spot_retry":true}`)
	if err != nil || !c.Maintain() || c.RotateDays != 30 || !c.SpotRetry {
		t.Fatalf("set: %+v %v", c, err)
	}
	for _, bad := range []string{`"prune":"yes"`, `"rotate_days":-1`, `"rotate_days":4000`} {
		if _, err := gitlab.ParseConfig(`{"projects":["a/b"],` + bad + `}`); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

// A runner that changed after the plan (another tag) is not deleted.
func TestPruneRunnerChanged(t *testing.T) {
	e := newPruneEnv(t)
	ctx := context.Background()
	old := e.runner(t, "jobvm/cpu=4", gitlab.ProjectRunner, "acme/old")
	plan, err := e.pruner().Plan(ctx)
	if err != nil || len(plan.Items) != 1 {
		t.Fatalf("plan %v %v", kinds(plan), err)
	}
	e.fake.Mu.Lock()
	e.fake.Runners[plan.Items[0].RunnerID].Tags = []string{"jobvm/cpu=4", "docker"}
	e.fake.Mu.Unlock()
	res, err := e.pruner().Apply(ctx, plan.Items[0])
	if err != nil || res != gitlab.PruneSkipped || !e.fake.HasRunner(old) {
		t.Errorf("apply of a changed runner: %s %v, runner kept %v", res, err, e.fake.HasRunner(old))
	}
}
