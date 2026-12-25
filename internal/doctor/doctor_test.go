// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

func TestRunOrderTimeoutPanic(t *testing.T) {
	checks := []provider.Check{
		{ID: "a", Run: func(context.Context) provider.Result { return provider.Result{Status: provider.Pass, Reason: "ok"} }},
		{ID: "b", Run: func(ctx context.Context) provider.Result {
			<-ctx.Done()
			time.Sleep(10 * time.Millisecond)
			return provider.Result{}
		}},
		{ID: "c", Run: func(context.Context) provider.Result { panic("boom") }},
	}
	rs := Run(context.Background(), checks, 2, 50*time.Millisecond)
	if rs[0].ID != "a" || rs[0].Status != provider.Pass {
		t.Errorf("a: %+v", rs[0])
	}
	if rs[1].Status != provider.Fail || !strings.Contains(rs[1].Reason, "timeout") {
		t.Errorf("b: %+v", rs[1])
	}
	if rs[2].Status != provider.Fail || !strings.Contains(rs[2].Reason, "a fault in JobVM (panic: string)") {
		t.Errorf("c: %+v", rs[2])
	}
	c := Counts(rs)
	if c[provider.Pass] != 1 || c[provider.Fail] != 2 {
		t.Errorf("counts %v", c)
	}
}

func TestWriteTextAndJSON(t *testing.T) {
	rs := []Report{
		{ID: "x.ok", Result: provider.Result{Status: provider.Pass, Reason: "fine", Details: []string{"hidden"}}},
		{ID: "x.bad", Result: provider.Result{Status: provider.Fail, Reason: "broken", Fix: "do this", Details: []string{"why"}}},
		{ID: "x.skip", Result: provider.Result{Status: provider.Skip, Reason: "no repo", Fix: "give --repo"}},
	}
	var b bytes.Buffer
	WriteText(&b, "head", rs, false)
	want := "head\nResult: 1 check failed, 0 warnings. Fix the FAIL lines first.\nFAIL x.bad: broken\n  - why\n  fix: do this\nSKIP x.skip: no repo\n  fix: give --repo\nPASS x.ok: fine\n1 pass, 0 warn, 1 fail, 1 skip\n"
	if b.String() != want {
		t.Errorf("text:\n%s\nwant:\n%s", b.String(), want)
	}
	b.Reset()
	if err := WriteJSON(&b, &provider.Install{Provider: "gcp", Name: "jobvm"}, rs); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Provider string
		Checks   []map[string]any
	}
	if err := json.Unmarshal(b.Bytes(), &doc); err != nil || doc.Provider != "gcp" || doc.Checks[1]["status"] != "FAIL" || doc.Checks[1]["fix"] != "do this" {
		t.Errorf("json: %s %v", b.String(), err)
	}
}

func TestPercentileShortTrunc(t *testing.T) {
	var v []time.Duration
	for i := 1; i <= 10; i++ {
		v = append(v, time.Duration(i)*time.Second)
	}
	if Percentile(v, 50) != 5*time.Second || Percentile(v, 90) != 9*time.Second || Percentile(v, 100) != 10*time.Second || Percentile(nil, 50) != 0 {
		t.Error("percentile")
	}
	for d, w := range map[time.Duration]string{45 * time.Second: "45s", 172 * time.Second: "172s", 17 * time.Minute: "17m", 3 * time.Hour: "3h", 72 * time.Hour: "3d"} {
		if Short(d) != w {
			t.Errorf("Short(%v) = %s, want %s", d, Short(d), w)
		}
	}
	if Trunc("a  b\nc", 10) != "a b c" || Trunc("abcdefghijk", 6) != "abc..." || Trunc("жжжжжжж", 5) != "жж..." {
		t.Error("trunc")
	}
	// Before textcut, n below 3 panicked (a negative slice index).
	if got := Trunc("abcdef", 2); got != "..." {
		t.Errorf("Trunc(abcdef, 2) = %q", got)
	}
}

// fakeGitHub is a small GitHub API. routes maps a path (with query) to a JSON body.
type fakeGitHub struct {
	routes map[string]any
	scopes string
	tokens map[string]bool // accepted static tokens; JWTs (with dots) are always accepted
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.Contains(tok, ".") && !g.tokens[tok] {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"message":"Bad credentials"}`)
		return
	}
	if g.scopes != "" && !strings.Contains(tok, ".") {
		w.Header().Set("X-OAuth-Scopes", g.scopes)
	}
	v, ok := g.routes[r.URL.RequestURI()]
	if !ok {
		v, ok = g.routes[r.URL.Path]
	}
	if !ok {
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	json.NewEncoder(w).Encode(v)
}

var t0 = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

func ghSetup(t *testing.T, g *fakeGitHub, cred provider.Credential, repos []string) *GitHubChecks {
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	inst := &provider.Install{ControllerURL: "https://ctl.example", RunnerScope: "repo", Owners: []string{"acme"},
		GitHubCredential: func(context.Context) (provider.Credential, error) { return cred, nil }}
	return &GitHubChecks{GH: &GH{BaseURL: srv.URL, HTTP: srv.Client()}, CLIToken: "cli", Install: inst,
		Repos: repos, Jobs: 10, Now: func() time.Time { return t0 }}
}

func check(t *testing.T, g *GitHubChecks, id string) provider.Result {
	t.Helper()
	for _, c := range g.Checks() {
		if c.ID == id {
			return c.Run(context.Background())
		}
	}
	t.Fatalf("no check %s", id)
	return provider.Result{}
}

func expect(t *testing.T, r provider.Result, s provider.Status, sub string) {
	t.Helper()
	all := r.Reason + " | " + strings.Join(r.Details, " | ")
	if r.Status != s || !strings.Contains(all, sub) {
		t.Errorf("got %s %q %v; want %s with %q", r.Status, r.Reason, r.Details, s, sub)
	}
}

func TestCLIToken(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, scopes: "repo, read:org", routes: map[string]any{"/user": map[string]any{"login": "op"}}}
	gc := ghSetup(t, g, provider.Credential{}, nil)
	expect(t, check(t, gc, "gh.cli-token"), provider.Pass, "op, scopes: repo read:org")
	g.scopes = "gist"
	expect(t, check(t, gc, "gh.cli-token"), provider.Warn, "op")
	gc.CLIToken = "bad"
	expect(t, check(t, gc, "gh.cli-token"), provider.Fail, "401")
	gc.CLIToken = ""
	expect(t, check(t, gc, "gh.cli-token"), provider.Skip, "no GITHUB_TOKEN")
}

func TestAuthToken(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"good": true}, scopes: "repo",
		routes: map[string]any{"/rate_limit": map[string]any{"resources": map[string]any{"core": map[string]any{"limit": 5000, "remaining": 4000}}}}}
	gc := ghSetup(t, g, provider.Credential{Kind: "token", Token: "good", Source: "secret s"}, nil)
	expect(t, check(t, gc, "gh.auth"), provider.Pass, "4000/5000")
	gc.Install.RunnerScope = "org"
	expect(t, check(t, gc, "gh.auth"), provider.Warn, "no admin:org scope")
	gc.Install.GitHubCredential = func(context.Context) (provider.Credential, error) {
		return provider.Credential{Kind: "token", Token: "placeholder", Source: "secret s"}, nil
	}
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "401")
	gc.Install.GitHubCredential = func(context.Context) (provider.Credential, error) {
		return provider.Credential{Kind: "none", Source: "secret a is empty; setup not done"}, nil
	}
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "setup not done")
	gc.Install.GitHubCredential = func(context.Context) (provider.Credential, error) {
		return provider.Credential{}, fmt.Errorf("HTTP 403: denied")
	}
	expect(t, check(t, gc, "gh.auth"), provider.Skip, "cannot read")
}

func testKey(t *testing.T) []byte {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

func TestAuthAppWebhookDeliveries(t *testing.T) {
	g := &fakeGitHub{routes: map[string]any{
		"/app": map[string]any{"slug": "jobvm-x", "events": []string{"workflow_job", "workflow_run"},
			"permissions": map[string]string{"actions": "write", "administration": "write", "metadata": "read", "contents": "read"}},
		"/app/installations": []any{map[string]any{"id": 1, "account": map[string]any{"login": "acme"}}},
		"/app/hook/config":   map[string]any{"url": "https://ctl.example/webhook"},
		"/app/hook/deliveries": []any{
			map[string]any{"id": 1, "guid": "a", "delivered_at": t0.Add(-10 * time.Minute), "status_code": 202, "event": "workflow_job"},
			map[string]any{"id": 2, "guid": "b", "delivered_at": t0.Add(-3 * time.Hour), "status_code": 401, "event": "workflow_job"},
		},
	}}
	cred := provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}
	gc := ghSetup(t, g, cred, nil)
	expect(t, check(t, gc, "gh.auth"), provider.Pass, "App jobvm-x, 1 installations")
	expect(t, check(t, gc, "gh.webhook"), provider.Pass, "App webhook")
	expect(t, check(t, gc, "gh.deliveries"), provider.Warn, "2 deliveries (2 webhooks) in 24h, 1 webhooks failed (0 in 1h)")
	// The janitor sent "b" again, and the redelivery got 2xx.
	g.routes["/app/hook/deliveries"] = append(g.routes["/app/hook/deliveries"].([]any),
		map[string]any{"id": 3, "guid": "b", "delivered_at": t0.Add(-2 * time.Hour), "redelivery": true, "status_code": 202, "event": "workflow_job"})
	expect(t, check(t, gc, "gh.deliveries"), provider.Pass, "INFO: 1 webhooks were delivered again")

	// An App of an older release has no workflow_run event: the jobs run,
	// so gh.auth passes. TestWorkflowRunEvent has the WARN.
	app := g.routes["/app"].(map[string]any)
	app["events"] = []string{"workflow_job"}
	r := check(t, gc, "gh.auth")
	expect(t, r, provider.Pass, "App jobvm-x, 1 installations")
	app["events"] = []string{"workflow_job", "workflow_run"}

	// No "contents: read": the runners work; the features that read
	// repository files do not. A WARN that names them.
	perms := app["permissions"].(map[string]string)
	delete(perms, "contents")
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Warn, "App has no contents: read")
	if !strings.Contains(r.Reason, ".github/jobvm.yml") {
		t.Errorf("the reason must name the features: %q", r.Reason)
	}
	perms["contents"] = "read"
	// Repository runners without "administration: write": a FAIL that
	// tells why.
	delete(perms, "administration")
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "administration:write")
	expect(t, r, provider.Fail, "repository self-hosted runners")
	perms["administration"] = "write"

	// No installation on an allowed owner: GitHub sends no job, so the
	// github stage fails (ok=false) with the install link.
	gc.Install.Owners = []string{"other"}
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "not installed on allowed owner other")
	if !strings.Contains(r.Fix, "https://github.com/apps/jobvm-x/installations/new") {
		t.Errorf("fix %q", r.Fix)
	}
	if r.Impact != "" {
		t.Errorf("no owner has the App, but the impact is %q", r.Impact)
	}
	// One of the owners has no App: the jobs of the others start.
	gc.Install.Owners = []string{"acme", "other", "third"}
	r = check(t, gc, "gh.auth")
	if r.Headline != "The GitHub App is not installed for other, third" || r.Impact != "Jobs of other, third do not start. Owners with the App are not affected." {
		t.Errorf("headline %q, impact %q", r.Headline, r.Impact)
	}
	gc.Install.Owners = []string{"other"}
	g.routes["/app/installations"] = []any{}
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "App jobvm-x has no installations")
	if !strings.Contains(r.Fix, "https://github.com/apps/jobvm-x/installations/new") || !strings.Contains(r.Fix, "Only select repositories") {
		t.Errorf("fix %q", r.Fix)
	}
	// A missing workflow_run event does not hide the missing installation.
	app["events"] = []string{"workflow_job"}
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "has no installations")
	app["events"] = []string{"workflow_job", "workflow_run"}
	g.routes["/app/installations"] = []any{map[string]any{"id": 1, "account": map[string]any{"login": "acme"}}}
	gc.Install.RunnerScope = "org"
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "organization_self_hosted_runners:write")
	// Organization runners do not need "administration: write".
	expect(t, r, provider.Fail, `administration: write, which runner_scope "org" does not need`)
	if strings.Contains(r.Reason, "administration") {
		t.Errorf("org scope must not ask for administration: %q", r.Reason)
	}
	perms["organization_self_hosted_runners"] = "write"
	delete(perms, "administration")
	gc.Install.Owners = nil
	expect(t, check(t, gc, "gh.auth"), provider.Pass, "App jobvm-x")
	g.routes["/app/hook/config"] = map[string]any{"url": "https://old.example/webhook"}
	expect(t, check(t, gc, "gh.webhook"), provider.Fail, "old.example")
}

// runner_scope "auto": gh.auth expects the permissions of each owner. An
// organization needs organization_self_hosted_runners: write, a personal
// account administration: write. A mixed install needs both.
func TestAuthAppAutoScope(t *testing.T) {
	perms := map[string]string{"actions": "write", "checks": "write", "metadata": "read", "contents": "read",
		"organization_self_hosted_runners": "write"}
	acme := map[string]any{"id": 1, "account": map[string]any{"login": "acme", "type": "Organization"}}
	bob := map[string]any{"id": 2, "account": map[string]any{"login": "bob", "type": "User"}}
	g := &fakeGitHub{routes: map[string]any{
		"/app": map[string]any{"slug": "jobvm-x", "events": []string{"workflow_job", "workflow_run"}, "permissions": perms,
			"owner": map[string]any{"login": "acme", "type": "Organization"}},
		"/app/installations": []any{acme},
	}}
	gc := ghSetup(t, g, provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}, nil)
	gc.Install.RunnerScope = "auto"

	// An organization only: no administration: write.
	r := check(t, gc, "gh.auth")
	expect(t, r, provider.Pass, "App jobvm-x")
	// An organization App made before "auto" has administration: write
	// too: a note, not a failure.
	perms["administration"] = "write"
	expect(t, check(t, gc, "gh.auth"), provider.Pass, `administration: write, which runner_scope "auto" does not need for acme`)
	delete(perms, "administration")
	// An organization App without the organization runner permission.
	delete(perms, "organization_self_hosted_runners")
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "organization_self_hosted_runners:write")
	perms["organization_self_hosted_runners"] = "write"

	// A mixed install: one organization owner, one user owner.
	gc.Install.Owners = []string{"acme", "bob"}
	g.routes["/app/installations"] = []any{acme, bob}
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "administration:write")
	expect(t, r, provider.Fail, "repository self-hosted runners")
	if strings.Contains(r.Reason, "organization_self_hosted_runners") {
		t.Errorf("the App has the organization permission: %q", r.Reason)
	}
	perms["administration"] = "write"
	expect(t, check(t, gc, "gh.auth"), provider.Pass, "App jobvm-x, 2 installations")

	// A user owner only.
	gc.Install.Owners = []string{"bob"}
	g.routes["/app/installations"] = []any{bob}
	delete(perms, "organization_self_hosted_runners")
	expect(t, check(t, gc, "gh.auth"), provider.Pass, "App jobvm-x, 1 installations")
	delete(perms, "administration")
	r = check(t, gc, "gh.auth")
	expect(t, r, provider.Fail, "administration:write")
	if strings.Contains(r.Reason, "organization_self_hosted_runners") {
		t.Errorf("a user owner needs no organization permission: %q", r.Reason)
	}
}

// The missing event workflow_run has its own WARN with the effect and the
// fix, also when gh.auth fails for another reason.
func TestWorkflowRunEvent(t *testing.T) {
	const id = "gh.workflow-run-event"
	app := map[string]any{"slug": "jobvm-x", "owner": map[string]any{"login": "acme", "type": "Organization"},
		"events":      []string{"workflow_job"},
		"permissions": map[string]string{"actions": "write", "administration": "write", "metadata": "read", "contents": "read"}}
	g := &fakeGitHub{routes: map[string]any{
		"/app":               app,
		"/app/installations": []any{map[string]any{"id": 1, "account": map[string]any{"login": "acme"}}},
	}}
	gc := ghSetup(t, g, provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}, nil)
	gc.Install.Owners = []string{"other"}
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "not installed on allowed owner other")
	r := check(t, gc, id)
	for _, want := range []string{"no event workflow_run", "run_paths", "run_facts", "path_filter"} {
		expect(t, r, provider.Warn, want)
	}
	for _, want := range []string{`"Workflow run"`, "https://github.com/organizations/acme/settings/apps/jobvm-x/permissions"} {
		if !strings.Contains(r.Fix, want) {
			t.Errorf("fix %q, want %s", r.Fix, want)
		}
	}
	app["events"] = []string{"workflow_job", "workflow_run"}
	expect(t, check(t, gc, id), provider.Pass, "has the event workflow_run")
	delete(g.routes, "/app")
	expect(t, check(t, gc, id), provider.Skip, "GET /app")
	for _, c := range []struct {
		cred provider.Credential
		want string
	}{
		{provider.Credential{Kind: "token", Token: "x"}, "not a GitHub App"},
		{provider.Credential{Kind: "none"}, "no GitHub credential"},
		{provider.Credential{Kind: "none", AppPending: true}, "App setup is not done"},
	} {
		expect(t, check(t, ghSetup(t, g, c.cred, nil), id), provider.Skip, c.want)
	}
}

func TestChecksPermission(t *testing.T) {
	inst := func(id int, login, typ, checks string) map[string]any {
		p := map[string]string{"actions": "write"}
		if checks != "" {
			p["checks"] = checks
		}
		return map[string]any{"id": id, "account": map[string]any{"login": login}, "target_type": typ, "permissions": p}
	}
	g := &fakeGitHub{routes: map[string]any{
		"/app": map[string]any{"slug": "jobvm-x", "owner": map[string]any{"login": "acme", "type": "Organization"},
			"permissions": map[string]string{"actions": "write"}},
		"/app/installations": []any{inst(1, "acme", "Organization", "")},
	}}
	cred := provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}
	gc := ghSetup(t, g, cred, nil)
	if StageOf("gh.checks-permission") != GitHub {
		t.Errorf("stage %s", StageOf("gh.checks-permission"))
	}
	// The App itself has no "checks: write": the fix links to its settings.
	r := check(t, gc, "gh.checks-permission")
	expect(t, r, provider.Warn, `App jobvm-x has no "checks: write"`)
	if !strings.Contains(r.Fix, "https://github.com/organizations/acme/settings/apps/jobvm-x/permissions") {
		t.Errorf("fix %q", r.Fix)
	}
	// The App has it; one installation did not accept it yet.
	g.routes["/app"] = map[string]any{"slug": "jobvm-x", "owner": map[string]any{"login": "op", "type": "User"},
		"permissions": map[string]string{"actions": "write", "checks": "write"}}
	g.routes["/app/installations"] = []any{inst(1, "acme", "Organization", "write"), inst(2, "op", "User", "")}
	r = check(t, gc, "gh.checks-permission")
	expect(t, r, provider.Warn, "1 of 2 installations did not accept")
	expect(t, r, provider.Warn, "https://github.com/settings/installations/2")
	if strings.Contains(strings.Join(r.Details, " "), "installations/1") {
		t.Errorf("details %v", r.Details)
	}
	// All installations accepted it.
	g.routes["/app/installations"] = []any{inst(1, "acme", "Organization", "write"), inst(2, "op", "User", "write")}
	expect(t, check(t, gc, "gh.checks-permission"), provider.Pass, "2 installations")
	// A token credential has no App permissions.
	gc.Install.GitHubCredential = func(context.Context) (provider.Credential, error) {
		return provider.Credential{Kind: "token", Token: "x"}, nil
	}
	expect(t, check(t, gc, "gh.checks-permission"), provider.Skip, "token")
}

func TestRepoWebhookAndDeliveries(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/hooks": []any{map[string]any{"id": 11, "active": true, "events": []string{"workflow_job"}, "config": map[string]any{"url": "https://ctl.example/webhook"}}},
		"/repos/acme/b/hooks": []any{map[string]any{"id": 12, "active": false, "events": []string{"workflow_job"}, "config": map[string]any{"url": "https://ctl.example/webhook"}}},
		"/repos/acme/c/hooks": []any{map[string]any{"id": 13, "active": true, "events": []string{"push"}, "config": map[string]any{"url": "https://elsewhere"}}},
		"/repos/acme/a/hooks/11/deliveries": []any{
			map[string]any{"id": 1, "delivered_at": t0.Add(-5 * time.Minute), "status_code": 500, "event": "workflow_job"},
			map[string]any{"id": 2, "delivered_at": t0.Add(-6 * time.Minute), "status_code": 200, "event": "workflow_job"},
		},
		"/repos/acme/b/hooks/12/deliveries": []any{},
	}}
	gc := ghSetup(t, g, provider.Credential{Kind: "token", Token: "x"}, []string{"acme/a", "acme/b", "acme/c"})
	r := check(t, gc, "gh.webhook")
	expect(t, r, provider.Fail, "1 of 3 targets")
	expect(t, r, provider.Fail, "/repos/acme/b: hook is not active")
	expect(t, r, provider.Fail, "/repos/acme/c: no hook to the controller")
	expect(t, check(t, gc, "gh.deliveries"), provider.Fail, "HTTP 500: 1")
	gc.Repos = nil
	expect(t, check(t, gc, "gh.webhook"), provider.Skip, "no --repo")
}

// An App install before the App setup has no repository hook. gh.webhook
// must not tell the user to add one (token mode advice): it is SKIP, and
// gh.auth is the FAIL that names the setup.
func TestWebhookAppPending(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{"/repos/acme/a/hooks": []any{}}}
	gc := ghSetup(t, g, provider.Credential{Kind: "none", Source: "secret a is empty; setup not done", AppPending: true}, []string{"acme/a"})
	r := check(t, gc, "gh.webhook")
	expect(t, r, provider.Skip, "App setup is not done")
	if strings.Contains(r.Fix, "add the hook") {
		t.Errorf("fix %q gives token mode advice", r.Fix)
	}
	expect(t, check(t, gc, "gh.auth"), provider.Fail, "setup not done")
	expect(t, check(t, gc, "gh.checks-permission"), provider.Skip, "App setup is not done")
	// Token mode with an empty token still checks the repository hooks.
	gc = ghSetup(t, g, provider.Credential{Kind: "none", Source: "secret t is empty"}, []string{"acme/a"})
	expect(t, check(t, gc, "gh.webhook"), provider.Fail, "no hook to the controller")
	expect(t, check(t, gc, "gh.checks-permission"), provider.Skip, "no GitHub credential")
}

// The check reads one page of 100 deliveries of a repository hook. A full
// page with no delivery older than 24 h is a cut list: the check covers
// less than 24 h, and the result tells it.
func TestRepoDeliveriesCut(t *testing.T) {
	var ds []any
	for i := range 100 {
		ds = append(ds, map[string]any{"id": i + 1, "delivered_at": t0.Add(-time.Duration(i) * time.Minute), "status_code": 200, "event": "workflow_job"})
	}
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/hooks":               []any{map[string]any{"id": 11, "active": true, "events": []string{"workflow_job"}, "config": map[string]any{"url": "https://ctl.example/webhook"}}},
		"/repos/acme/a/hooks/11/deliveries": ds,
	}}
	gc := ghSetup(t, g, provider.Credential{Kind: "token", Token: "x"}, []string{"acme/a"})
	r := check(t, gc, "gh.deliveries")
	expect(t, r, provider.Pass, "100 deliveries (100 webhooks) in less than 24h (the list is cut)")
	expect(t, r, provider.Pass, "/repos/acme/a: the list stops at one page of 100 deliveries: the check covers the last 1h of this hook, not 24h")
	// One delivery older than 24 h: the page reaches the start of the window.
	ds[99] = map[string]any{"id": 100, "delivered_at": t0.Add(-25 * time.Hour), "status_code": 200, "event": "workflow_job"}
	r = check(t, gc, "gh.deliveries")
	expect(t, r, provider.Pass, "99 deliveries (99 webhooks) in 24h")
	if hasDetail(r, "the list stops") {
		t.Errorf("details %v", r.Details)
	}
}

func TestStuck(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/actions/runs": map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}},
		"/repos/acme/a/actions/runs/1/jobs": map[string]any{"jobs": []any{
			map[string]any{"id": 8, "status": "queued", "labels": []string{"jobvm/cpu=2"}, "created_at": t0.Add(-20 * time.Minute)},
			map[string]any{"id": 9, "status": "queued", "labels": []string{"jobvm"}, "created_at": t0.Add(-time.Minute)},
		}},
	}}
	gc := ghSetup(t, g, provider.Credential{}, []string{"acme/a"})
	expect(t, check(t, gc, "gh.stuck"), provider.Warn, "acme/a job 8 queued 20m: jobvm/cpu=2")
	// The reason of the job comes from the lines of the controller.
	gc.JobWhys = func(_ context.Context, _ time.Time, ids []int64) (map[int64]events.Why, error) {
		if len(ids) != 1 || ids[0] != 8 {
			t.Errorf("ids %v", ids)
		}
		return map[int64]events.Why{8: {Code: "held", Reason: "the install is paused", Next: "set the mode active"}}, nil
	}
	r := check(t, gc, "gh.stuck")
	expect(t, r, provider.Warn, "acme/a job 8 queued 20m: jobvm/cpu=2; reason: the install is paused")
	if !strings.Contains(r.Fix, "job 8: set the mode active") {
		t.Errorf("fix %q", r.Fix)
	}
	// A VM of the project can write the line of an unchecked reason: it must
	// not become the fix, which has no place for the note.
	gc.JobWhys = func(context.Context, time.Time, []int64) (map[int64]events.Why, error) {
		return map[int64]events.Why{8: {Code: "denied", Reason: "x", Next: "add the owner to allowed_owners", Unchecked: true}}, nil
	}
	if r := check(t, gc, "gh.stuck"); strings.Contains(r.Fix, "allowed_owners") || !hasDetail(r, "reason (not checked") {
		t.Errorf("unchecked reason: fix %q, details %q", r.Fix, r.Details)
	}
	gc.JobWhys = func(context.Context, time.Time, []int64) (map[int64]events.Why, error) {
		return nil, errors.New("HTTP 403")
	}
	expect(t, check(t, gc, "gh.stuck"), provider.Warn, "no reason of the jobs: HTTP 403")
	g.routes["/repos/acme/a/actions/runs/1/jobs"] = map[string]any{"jobs": []any{}}
	expect(t, check(t, gc, "gh.stuck"), provider.Pass, "0 jobvm jobs queued")
}

// A waiting job that the install ignores shows with its reason. It gives
// no WARN in gh.stuck: with more than one install it is normal.
func TestIgnoredJobsShow(t *testing.T) {
	job := func(id int, label string) map[string]any {
		return map[string]any{"id": id, "status": "queued", "labels": []string{label}, "created_at": t0.Add(-20 * time.Minute)}
	}
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/actions/runs":        map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}},
		"/repos/acme/a/actions/runs/1/jobs": map[string]any{"jobs": []any{job(3, "jobvm/cpu=2"), job(4, "jobvm-cpu=2"), job(5, "ubuntu-latest")}},
	}}
	gc := ghSetup(t, g, provider.Credential{}, []string{"acme/a"})
	gc.Install.Env = "test"
	r := check(t, gc, "gh.latency")
	expect(t, r, provider.Warn, "acme/a job 3 queued 20m: the label has no valid env=")
	expect(t, r, provider.Warn, `the label "jobvm-cpu=2" is not a JobVM label`)
	if !strings.Contains(r.Fix, "runs-on: jobvm/cpu=2/env=test") || hasDetail(r, "job 5") {
		t.Errorf("fix %q, details %v", r.Fix, r.Details)
	}
	r = check(t, gc, "gh.stuck")
	expect(t, r, provider.Pass, "this install ignores 2 more waiting jobs, for example: acme/a job 3")
}

func TestLatency(t *testing.T) {
	job := func(id int, wait time.Duration, status string, labels ...string) map[string]any {
		created := t0.Add(-time.Hour)
		m := map[string]any{"id": id, "status": status, "labels": labels, "created_at": created}
		if status != "queued" {
			m["started_at"] = created.Add(wait)
		}
		return m
	}
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/actions/runs": map[string]any{"workflow_runs": []any{map[string]any{"id": 1}, map[string]any{"id": 2}}},
		"/repos/acme/a/actions/runs/1/jobs": map[string]any{"jobs": []any{
			job(1, 20*time.Second, "completed", "jobvm/cpu=2"), job(2, 40*time.Second, "completed", "jobvm"),
			job(3, time.Hour, "completed", "ubuntu-latest"),
		}},
		"/repos/acme/a/actions/runs/2/jobs": map[string]any{"jobs": []any{
			job(4, 60*time.Second, "completed", "jobvm", "cpu=4"), job(5, 0, "queued", "jobvm/cpu=8"),
		}},
	}}
	gc := ghSetup(t, g, provider.Credential{}, []string{"acme/a"})
	r := check(t, gc, "gh.latency")
	expect(t, r, provider.Pass, "n=3 p50 40s p90 60s")
	expect(t, r, provider.Pass, "1 jobs still queued")
	g.routes["/repos/acme/a/actions/runs/2/jobs"] = map[string]any{"jobs": []any{job(6, 10*time.Minute, "completed", "jobvm")}}
	expect(t, check(t, gc, "gh.latency"), provider.Warn, "p90 10m")
	gc.Repos = nil
	r = check(t, gc, "gh.latency")
	expect(t, r, provider.Skip, "needs --repo")
	// The SKIP fix names only what is missing.
	if r.Fix != "add --repo owner/name" {
		t.Errorf("fix: %q", r.Fix)
	}
	gc.Repos, gc.CLIToken = []string{"acme/a"}, ""
	if r := check(t, gc, "gh.stuck"); r.Fix != "export GITHUB_TOKEN or run gh auth login" {
		t.Errorf("stuck fix: %q", r.Fix)
	}
}

// A second install with its own env shares the repository with the
// default install. Its first-job stage must not count the jobs of the
// other install: a new install with no job is WARN, not PASS.
func TestLatencyStuckEnv(t *testing.T) {
	created := t0.Add(-time.Hour)
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/actions/runs": map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}},
		"/repos/acme/a/actions/runs/1/jobs": map[string]any{"jobs": []any{
			map[string]any{"id": 1, "status": "completed", "labels": []string{"jobvm/cpu=2"}, "created_at": created, "started_at": created.Add(30 * time.Second)},
			map[string]any{"id": 2, "status": "completed", "labels": []string{"jobvm/cpu=2/env=byo"}, "created_at": created, "started_at": created.Add(50 * time.Second)},
			map[string]any{"id": 3, "status": "queued", "labels": []string{"jobvm/cpu=2"}, "created_at": t0.Add(-20 * time.Minute)},
		}},
	}}
	gc := ghSetup(t, g, provider.Credential{}, []string{"acme/a"})
	expect(t, check(t, gc, "gh.latency"), provider.Pass, "n=1 p50 30s")
	expect(t, check(t, gc, "gh.stuck"), provider.Warn, "job 3")
	gc.Install.Env = "production"
	expect(t, check(t, gc, "gh.latency"), provider.Pass, "n=1 p50 30s")
	gc.Install.Env = "byo"
	expect(t, check(t, gc, "gh.latency"), provider.Pass, "n=1 p50 50s")
	expect(t, check(t, gc, "gh.stuck"), provider.Pass, "0 jobvm jobs queued")
	gc.Install.Env = "fresh"
	r := check(t, gc, "gh.latency")
	expect(t, r, provider.Warn, "no started jobvm jobs with env=fresh found")
	// The fix names the label of a job for this install.
	if !strings.Contains(r.Fix, "runs-on: jobvm/cpu=2/env=fresh. If another install") {
		t.Errorf("fix: %q", r.Fix)
	}
	// The env of the controller is not known: --env counts, as in NextStep.
	gc.Install.Env = ""
	gc.Env = "byo"
	expect(t, check(t, gc, "gh.latency"), provider.Pass, "n=1 p50 50s")
	gc.Install.Env = "fresh" // a known env wins over --env
	expect(t, check(t, gc, "gh.latency"), provider.Warn, "env=fresh")
}
