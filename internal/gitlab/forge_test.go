// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/provider/forgetest"
)

// A signing token in the GitLab form: whsec_ and base64 of the key.
const signingToken = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// jobBody is a Job Hook body in the form of the GitLab docs example.
func jobBody(id int64, status string) []byte {
	return fmt.Appendf(nil, `{"object_kind":"build","ref":"main","tag":false,"build_id":%d,"build_name":"test","build_stage":"test",`+
		`"build_status":%q,"build_created_at":"2026-11-28T11:59:00.000Z","build_started_at":null,"build_finished_at":null,`+
		`"pipeline_id":77,"project_id":380,"project_name":"acme / web","retries_count":0,`+
		`"project":{"id":380,"path_with_namespace":"acme/web","web_url":"https://gitlab.example.com/acme/web"},`+
		`"runner":null}`, id, status)
}

func signed(secret []byte, event string, body []byte, at time.Time) http.Header {
	h := http.Header{}
	h.Set(gitlab.HeaderEvent, event)
	h.Set(gitlab.HeaderID, "msg_2b8Kf")
	h.Set(gitlab.HeaderTimestamp, fmt.Sprint(at.Unix()))
	h.Set(gitlab.HeaderSignature, gitlab.Sign(secret, "msg_2b8Kf", at, body))
	return h
}

// TestForgeContract runs the forge port contract (provider/forgetest) on
// the GitLab adapter against the fake GitLab.
func TestForgeContract(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Token = "glpat-test"
	fake.Projects["acme/web"] = 380

	secret := []byte(signingToken)
	job := jobBody(1977, "pending")
	ping := []byte(`{"object_kind":"push","ref":"refs/heads/main","project_id":380}`)
	tags := []string{"jobvm/cpu=4"}
	forgetest.Run(t, forgetest.Harness{
		Forge:        &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL(), Token: "glpat-test"}, Now: func() time.Time { return t0 }},
		Secret:       secret,
		JobWebhook:   forgetest.Webhook{Header: signed(secret, gitlab.EventJob, job, t0), Body: job},
		Want:         provider.JobEvent{Action: "queued", JobID: 1977, Owner: "acme", Repo: "web"},
		OtherWebhook: forgetest.Webhook{Header: signed(secret, "Push Hook", ping, t0), Body: ping},
		Request: provider.CredentialRequest{
			Target: provider.ForgeTarget{Owner: "acme", Repo: "web"},
			Name:   gitlab.RunnerName("jobvm", tags[0]), Labels: tags,
		},
		Scope:      provider.ScopeLabelSet,
		Registered: fake.HasRunner,
		// The one-time fetch: the metadata has no token (TM-1).
		Fetched: true,
		Fail: func(status int) {
			fake.Mu.Lock()
			defer fake.Mu.Unlock()
			fake.Fail = status
		},
		FailDelete: func(status int) {
			fake.Mu.Lock()
			defer fake.Mu.Unlock()
			fake.FailRoute["DELETE /runners/:id"] = status
		},
	})
}

func TestParseWebhookFields(t *testing.T) {
	f := &gitlab.Forge{Client: &gitlab.Client{}, Now: func() time.Time { return t0 }}
	secret := []byte(signingToken)
	body := jobBody(5, "pending")
	ev, err := f.ParseWebhook(signed(secret, gitlab.EventJob, body, t0), body, secret)
	if err != nil {
		t.Fatal(err)
	}
	if ev.ProjectID != 380 || ev.RunID != 77 || ev.RunAttempt != 1 || ev.Conclusion != "pending" || ev.Action != "queued" ||
		ev.URL != "https://gitlab.example.com/acme/web/-/jobs/5" || !ev.Created.Equal(t0.Add(-time.Minute)) || len(ev.Labels) != 0 {
		t.Errorf("event %+v", *ev)
	}
}

func TestSignatureRules(t *testing.T) {
	secret := []byte(signingToken)
	body := jobBody(1, "created")
	ok := func(h http.Header, s []byte, now time.Time) bool {
		return gitlab.VerifySignature(s, h, body, now, 0)
	}
	h := signed(secret, gitlab.EventJob, body, t0)
	if !ok(h, secret, t0) {
		t.Fatal("a valid signature fails")
	}
	if !ok(h, secret, t0.Add(4*time.Minute)) || ok(h, secret, t0.Add(6*time.Minute)) || ok(h, secret, t0.Add(-6*time.Minute)) {
		t.Error("the replay window is not 5 min")
	}
	// More signatures in one header (a key rotation): one match is enough.
	h2 := h.Clone()
	h2.Set(gitlab.HeaderSignature, "v1,AAAA v2,BBBB "+h.Get(gitlab.HeaderSignature))
	if !ok(h2, secret, t0) {
		t.Error("the second signature of the header is not checked")
	}
	// The id is part of the signed content.
	h3 := h.Clone()
	h3.Set(gitlab.HeaderID, "msg_other")
	if ok(h3, secret, t0) {
		t.Error("a changed webhook-id passes")
	}
	// The legacy token alone is refused, also when it is the secret.
	legacy := http.Header{}
	legacy.Set(gitlab.HeaderEvent, gitlab.EventJob)
	legacy.Set("X-Gitlab-Token", signingToken)
	if ok(legacy, secret, t0) {
		t.Error("the legacy X-Gitlab-Token passes")
	}
	// A bad base64 token is no key.
	if ok(h, []byte("whsec_!!!"), t0) {
		t.Error("a bad signing token passes")
	}
	// A token without the prefix is the raw key.
	raw := []byte("plain-key")
	if !ok(signed(raw, gitlab.EventJob, body, t0), raw, t0) {
		t.Error("a raw key fails")
	}
}

func TestNotBuildObject(t *testing.T) {
	f := &gitlab.Forge{Client: &gitlab.Client{}, Now: func() time.Time { return t0 }}
	secret := []byte(signingToken)
	body := []byte(`{"object_kind":"pipeline"}`)
	if _, err := f.ParseWebhook(signed(secret, gitlab.EventJob, body, t0), body, secret); err == nil || !strings.Contains(err.Error(), "not a job event") {
		t.Errorf("err %v, want not a job event", err)
	}
}

func TestRunnerCredentialStoreAndReset(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Groups["acme"] = 9
	ctx := context.Background()
	store := &gitlab.MemTokens{}
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: store}
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme"}, Name: "jobvm-x-1", Labels: []string{"jobvm/cpu=2"}}
	c1, err := f.RunnerCredential(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	r := fake.Runner("jobvm-x-1")
	if r == nil || r.Type != "group_type" || r.OwnerID != 9 || r.AccessLevel != "ref_protected" || r.Tags[0] != "jobvm/cpu=2" {
		t.Fatalf("runner %+v", r)
	}
	// The second call uses the store: no new runner, the same token.
	c2, err := f.RunnerCredential(ctx, req)
	if err != nil || c2.Secret != c1.Secret || fake.Count("POST /user/runners") != 1 {
		t.Errorf("second call: %v %v, creates %d", c2, err, fake.Count("POST /user/runners"))
	}
	// A new process with an empty store: a reset of the existing runner.
	f2 := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}}
	c3, err := f2.RunnerCredential(ctx, req)
	if err != nil || c3.Secret == c1.Secret || c3.RunnerID != c1.RunnerID || fake.Count("POST /user/runners") != 1 ||
		fake.Count("POST /runners/:id/reset_authentication_token") != 1 {
		t.Errorf("reset: %v %v", c3, err)
	}
	// Unprotected runners.
	f3 := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Unprotected: true}
	if _, err := f3.RunnerCredential(ctx, provider.CredentialRequest{Target: req.Target, Name: "jobvm-x-2", Labels: req.Labels}); err != nil {
		t.Fatal(err)
	}
	if r := fake.Runner("jobvm-x-2"); r.AccessLevel != "not_protected" {
		t.Errorf("access level %q", r.AccessLevel)
	}
}

func TestTokenRedacted(t *testing.T) {
	tok := gitlab.Token("glpat-secret-value")
	var b strings.Builder
	slog.New(slog.NewTextHandler(&b, nil)).Info("x", "t", tok)
	c := gitlab.Client{Token: tok}
	for _, s := range []string{fmt.Sprint(tok), fmt.Sprintf("%#v", tok), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), b.String()} {
		if strings.Contains(s, "secret-value") {
			t.Errorf("token in %q", s)
		}
	}
}

func TestErrorHasNoToken(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Token = "glpat-right"
	c := &gitlab.Client{BaseURL: fake.URL(), Token: "glpat-wrong-secret"}
	_, err := c.Job(context.Background(), "acme/web", 1)
	if err == nil || strings.Contains(err.Error(), "wrong-secret") || !strings.Contains(err.Error(), "401") {
		t.Errorf("err %v", err)
	}
}

func TestPendingJobsPages(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Projects["acme/web"] = 380
	fake.PerPage = 2
	for i := int64(1); i <= 5; i++ {
		fake.Jobs[i] = &gitlabtest.Job{ID: i, ProjectID: 380, Status: "pending", Tags: []string{"jobvm"}, CreatedAt: t0}
	}
	fake.Jobs[6] = &gitlabtest.Job{ID: 6, ProjectID: 380, Status: "running"}
	c := &gitlab.Client{BaseURL: fake.URL()}
	jobs, more, err := c.PendingJobs(context.Background(), "acme/web", 2)
	if err != nil || len(jobs) != 4 || !more || jobs[0].ID != 5 {
		t.Errorf("2 pages: %d jobs, more %v, err %v", len(jobs), more, err)
	}
	jobs, more, err = c.PendingJobs(context.Background(), "380", 5)
	if err != nil || len(jobs) != 5 || more || !jobs[0].CreatedAt.Equal(t0) || jobs[0].TagList[0] != "jobvm" {
		t.Errorf("all pages: %d jobs, more %v, err %v", len(jobs), more, err)
	}
}

func TestMapTags(t *testing.T) {
	for _, c := range []struct {
		tags []string
		want string
		why  string
	}{
		{[]string{"jobvm/cpu=4/ram=16"}, "jobvm/cpu=4/ram=16", ""},
		{[]string{"jobvm"}, "jobvm", ""},
		{[]string{"docker", "linux"}, "", gitlab.TagNone},
		{nil, "", gitlab.TagNone},
		{[]string{"jobvm/cpu=4", "docker"}, "", gitlab.TagMore},
		{[]string{"jobvm/cpu=4", "jobvm/cpu=8"}, "", gitlab.TagMore},
		{[]string{"jobvm/cpu=banana"}, "", gitlab.TagBad},
		{[]string{"jobvm/\ncpu=4"}, "", gitlab.TagBad},
		{[]string{"jobvm/cpu=4\t/ram=16"}, "", gitlab.TagBad},
	} {
		l, why := gitlab.MapTags(c.tags)
		got := strings.Join(l, ",")
		if got != c.want || why != c.why {
			t.Errorf("MapTags(%q) = %q %q, want %q %q", c.tags, got, why, c.want, c.why)
		}
	}
}

// TestTagError: the text of a wrong tag is the text of a GitHub job, on
// one safe line.
func TestTagError(t *testing.T) {
	for _, c := range []struct {
		tags []string
		want string
	}{
		{[]string{"jobvm/cpu=4"}, ""},
		{[]string{"docker"}, ""},
		{[]string{"jobvm/cpu=4", "docker"}, "exactly one tag"},
		{[]string{"jobvm/cpus=4"}, `unknown key "cpus"; did you mean "cpu=4"?`},
		{[]string{"jobvm/\ncpu=4"}, "control character"},
		{[]string{"jobvm/\x1b[31m=" + strings.Repeat("x", 4000)}, `unknown key "\x1b[31m"`},
	} {
		_, why := gitlab.MapTags(c.tags)
		got := gitlab.TagError(c.tags, why)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) || len(got) > 300 || strings.ContainsAny(got, "\x1b\n") {
			t.Errorf("TagError(%.60q) = %q, want %q", c.tags, got, c.want)
		}
	}
}

func TestConfig(t *testing.T) {
	if c, err := gitlab.ParseConfig(""); c != nil || err != nil {
		t.Errorf("empty: %v %v", c, err)
	}
	if _, err := gitlab.ParseConfig(`{"url":"https://gitlab.com"}`); err == nil {
		t.Error("no projects and no groups: no error")
	}
	if _, err := gitlab.ParseConfig(`{"url":"gitlab.com","projects":["a/b"]}`); err == nil {
		t.Error("a URL without a scheme: no error")
	}
	c, err := gitlab.ParseConfig(`{"projects":["Acme/Web/","123"],"groups":["/tools"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if c.URL != gitlab.DefaultURL || c.PollProjects != gitlab.DefaultPollProjects {
		t.Errorf("defaults %+v", c)
	}
	for _, x := range []struct {
		path string
		id   int64
		ok   bool
	}{
		{"acme/web", 0, true}, {"acme/other", 0, false}, {"x/y", 123, true}, {"tools/sub/p", 0, true}, {"toolsx/p", 0, false}, {"tools", 0, false},
	} {
		if got := c.Allowed(x.path, x.id); got != x.ok {
			t.Errorf("Allowed(%q, %d) = %v", x.path, x.id, got)
		}
	}
}

func TestRunnerName(t *testing.T) {
	a, b := gitlab.RunnerName("jobvm", "jobvm/cpu=4"), gitlab.RunnerName("jobvm", "jobvm/cpu=8")
	if a == b || !strings.HasPrefix(a, "jobvm-jobvm-") || len(a) != len("jobvm-jobvm-")+12 {
		t.Errorf("names %q %q", a, b)
	}
}

// GitLab lists the runners of the ancestor groups for a subgroup too. The
// runner of the parent group has the same name for the same tag. A runner
// credential of the subgroup must not reset the token of the parent.
func TestSubgroupRunnerIsNotTheParentRunner(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Groups["tools"], fake.Groups["tools/sub"] = 90, 91
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: &gitlab.MemTokens{}}
	get := func(owner string) *provider.RunnerCredential {
		t.Helper()
		c, err := f.RunnerCredential(context.Background(), provider.CredentialRequest{Target: provider.ForgeTarget{Owner: owner},
			Name: "jobvm-x-1", Labels: []string{"jobvm/cpu=2"}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	parent, sub := get("tools"), get("tools/sub")
	if parent.RunnerID == sub.RunnerID {
		t.Fatalf("one runner %d for the group and its subgroup", sub.RunnerID)
	}
	if got := fake.Runners[parent.RunnerID].Token; got != parent.Secret {
		t.Error("the token of the parent group runner changed")
	}
	if got := fake.Runners[sub.RunnerID].OwnerID; got != 91 {
		t.Errorf("the runner of the subgroup is in group %d", got)
	}
	if err := f.Cleanup(context.Background(), provider.ForgeTarget{Owner: "tools/sub"}, "jobvm-x-1"); err != nil {
		t.Fatal(err)
	}
	if fake.Runners[parent.RunnerID] == nil || fake.Runners[sub.RunnerID] != nil {
		t.Error("the cleanup of the subgroup did not delete only its runner")
	}
}

// A change of gitlab.unprotected_runners from true to false must protect
// the runner that exists: its token is in the store, and GitLab gives it
// the jobs of fork merge requests until its access level changes.
func TestRunnerCredentialProtectsAnEarlierRunner(t *testing.T) {
	ctx := context.Background()
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme", Repo: "web"}, Name: "jobvm-x-1", Labels: []string{"jobvm/cpu=2"}}
	setup := func(t *testing.T) (*gitlabtest.Fake, *gitlab.MemTokens) {
		fake := gitlabtest.New()
		t.Cleanup(fake.Close)
		fake.Projects["acme/web"] = 380
		store := &gitlab.MemTokens{}
		f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: store, Unprotected: true}
		if _, err := f.RunnerCredential(ctx, req); err != nil {
			t.Fatal(err)
		}
		return fake, store
	}
	calls := map[string]func(f *gitlab.Forge) error{
		"launch": func(f *gitlab.Forge) error { _, err := f.RunnerCredential(ctx, req); return err },
		"setup":  func(f *gitlab.Forge) error { _, err := f.EnsureRunner(ctx, req); return err },
		"rotate": func(f *gitlab.Forge) error { _, err := f.RotateToken(ctx, req); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			fake, store := setup(t)
			f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: store}
			for range 2 {
				if err := call(f); err != nil {
					t.Fatal(err)
				}
			}
			if r := fake.Runner("jobvm-x-1"); r.AccessLevel != "ref_protected" {
				t.Errorf("access level %q, want ref_protected", r.AccessLevel)
			}
			if n := fake.Count("GET /runners/:id"); n != 1 {
				t.Errorf("%d runner reads, want 1 for each process", n)
			}
		})
	}
	t.Run("earlier name", func(t *testing.T) {
		fake, store := setup(t)
		f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: store, Earlier: func(string, []string) string { return "jobvm-x-1" }}
		r := req
		r.Name = "jobvm-x-id-1"
		if c, err := f.RunnerCredential(ctx, r); err != nil || c.Name != "jobvm-x-1" {
			t.Fatalf("%v %v", c, err)
		}
		if r := fake.Runner("jobvm-x-1"); r.AccessLevel != "ref_protected" {
			t.Errorf("access level %q, want ref_protected", r.AccessLevel)
		}
	})
	t.Run("the access level cannot be read", func(t *testing.T) {
		fake, store := setup(t)
		fake.Fail = 403
		f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Tokens: store}
		if c, err := f.RunnerCredential(ctx, req); err == nil {
			t.Errorf("a credential of a runner with an unknown access level: %v", c)
		}
	})
}
