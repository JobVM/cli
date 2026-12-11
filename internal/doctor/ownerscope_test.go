// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// gh.runner-scope for an install with an organization owner and a
// personal owner (allowed_owners = [org, user]).
func TestRunnerScopePerOwner(t *testing.T) {
	orgPerms := map[string]string{"actions": "write", "organization_self_hosted_runners": "write"}
	userPerms := map[string]string{"actions": "write", "administration": "write"}
	acme := map[string]any{"id": 1, "account": map[string]any{"login": "acme", "type": "Organization"}, "target_type": "Organization", "permissions": orgPerms}
	user := map[string]any{"id": 2, "account": map[string]any{"login": "octo-user", "type": "User"}, "target_type": "User", "permissions": userPerms}
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/app/installations": []any{acme, user},
		"/users/ghost-org":   map[string]any{"type": "Organization"},
	}}
	gc := ghSetup(t, g, provider.Credential{Kind: "app", AppID: 7, PrivateKey: testKey(t)}, nil)
	gc.Install.Owners = []string{"acme", "octo-user"}
	if StageOf("gh.runner-scope") != GitHub {
		t.Errorf("stage %s", StageOf("gh.runner-scope"))
	}

	// "auto": organization runners for acme, repository runners for the user.
	gc.Install.RunnerScope = "auto"
	r := check(t, gc, "gh.runner-scope")
	expect(t, r, provider.Pass, "runner scope: acme org, octo-user repo")
	expect(t, r, provider.Pass, `octo-user: account User, runner_scope "auto", scope repo: needs administration: write: the installation has it`)
	expect(t, r, provider.Pass, `acme: account Organization, runner_scope "auto", scope org: needs organization_self_hosted_runners: write: the installation has it`)

	// "repo": repository runners for each owner. acme lacks
	// administration: write on its installation.
	gc.Install.RunnerScope = "repo"
	r = check(t, gc, "gh.runner-scope")
	expect(t, r, provider.Fail, "the installation of acme lacks administration: write (repository runners)")
	if !strings.Contains(r.Fix, "https://github.com/organizations/acme/settings/installations/1") || !strings.Contains(r.Fix, "Repository permissions > Administration") {
		t.Errorf("fix %q", r.Fix)
	}
	orgPerms["administration"] = "write"
	expect(t, check(t, gc, "gh.runner-scope"), provider.Pass, "runner scope: acme repo, octo-user repo")
	delete(orgPerms, "administration")

	// The user installation did not accept administration: write: a FAIL
	// with the fix text, for "auto" and for "repo".
	delete(userPerms, "administration")
	for _, sc := range []string{"auto", "repo"} {
		gc.Install.RunnerScope = sc
		gc.Install.Owners = []string{"octo-user"}
		r = check(t, gc, "gh.runner-scope")
		expect(t, r, provider.Fail, "the installation of octo-user lacks administration: write (repository runners); a personal account has no organization runners")
		expect(t, r, provider.Fail, "the installation has none")
		if !strings.Contains(r.Fix, "https://github.com/settings/installations/2") || !strings.Contains(r.Fix, "accepts the new permission") {
			t.Errorf("%s: fix %q", sc, r.Fix)
		}
	}
	userPerms["administration"] = "write"

	// "org" for a personal account: GitHub has no organization runners.
	gc.Install.RunnerScope = "org"
	r = check(t, gc, "gh.runner-scope")
	expect(t, r, provider.Fail, "octo-user is a personal account: it has no organization runners")
	if !strings.Contains(r.Fix, `runner_scope = "auto"`) {
		t.Errorf("fix %q", r.Fix)
	}

	// "auto" and an organization App made before "auto" (administration
	// only): the controller keeps repository runners for it.
	gc.Install.RunnerScope = "auto"
	gc.Install.Owners = []string{"acme"}
	delete(orgPerms, "organization_self_hosted_runners")
	orgPerms["administration"] = "write"
	expect(t, check(t, gc, "gh.runner-scope"), provider.Pass, "runner scope: acme repo")
	orgPerms["organization_self_hosted_runners"] = "write"
	delete(orgPerms, "administration")

	// An owner without an installation: the type from GET /users/NAME.
	gc.Install.Owners = []string{"acme", "ghost-org"}
	r = check(t, gc, "gh.runner-scope")
	expect(t, r, provider.Warn, "ghost-org has no installation of the App")
	expect(t, r, provider.Warn, "ghost-org: account Organization")

	// No secret value in the result.
	all := r.Reason + r.Fix + strings.Join(r.Details, " ")
	if strings.Contains(all, "PRIVATE KEY") || strings.Contains(all, "Bearer") || strings.Contains(all, "cli") {
		t.Errorf("secret in the result: %q", all)
	}

	// A token credential: the type and the scope, no permission check.
	gc.Install.Owners = []string{"octo-user"}
	g.routes["/users/octo-user"] = map[string]any{"type": "User"}
	gc.Install.GitHubCredential = func(context.Context) (provider.Credential, error) {
		return provider.Credential{Kind: "token", Token: "x"}, nil
	}
	expect(t, check(t, gc, "gh.runner-scope"), provider.Pass, `octo-user: account User, runner_scope "auto", scope repo: needs administration: write (a token credential`)
}
