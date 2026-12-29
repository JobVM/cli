// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

// web returns the web base URL of the GitHub of the install.
func (g *GitHubChecks) web() string { return g.GH.WebURLOrDefault() }

// hostCheck is gh.host: the GitHub host of the install and, on GitHub
// Enterprise Server, the release version (docs/ghes.md).
//
//   - github.com: pass.
//   - GHE.com: pass. GitHub runs the release; the API is the cloud API.
//   - GHES: GET /meta gives installed_version. A release before
//     github.MinGHES fails: it has no just-in-time runner API. A
//     runner_version below the minimum runner version of the release
//     warns: GHES refuses an older runner.
func (g *GitHubChecks) hostCheck(ctx context.Context) provider.Result {
	web := g.web()
	h, err := github.ParseHost(web)
	if err != nil {
		return provider.Result{Status: provider.Warn, Reason: "the GitHub web URL " + web + " is not known: " + err.Error(),
			Fix: "set github_host to github.com, NAME.ghe.com or the host name of your GitHub Enterprise Server"}
	}
	switch h.Kind() {
	case github.Dotcom:
		return provider.Result{Status: provider.Pass, Reason: "github.com"}
	case github.GHECom:
		return provider.Result{Status: provider.Pass, Reason: "GHE.com (data residency): " + h.Name()}
	}
	// /meta needs no token on a public GHES instance. A private-mode
	// instance needs one: the CLI token goes with the call when it is
	// set.
	var meta struct {
		InstalledVersion string `json:"installed_version"`
	}
	if _, err := g.GH.Get(ctx, g.CLIToken, "/meta", &meta); err != nil {
		r := provider.Result{Status: provider.Warn, Reason: "GHES " + h.Name() + ": GET /meta: " + err.Error(),
			Fix: "check that this machine reaches https://" + h.Name() + "/api/v3/meta, then run jobvm doctor --only gh.host"}
		if g.CLIToken == "" {
			r.Fix = "export GITHUB_TOKEN with a token of " + h.Name() + " (a private-mode instance needs one for /meta)"
		}
		return r
	}
	v, err := github.ParseVersion(meta.InstalledVersion)
	if err != nil {
		return provider.Result{Status: provider.Warn,
			Reason: fmt.Sprintf("GHES %s: installed_version %q is not a version", h.Name(), meta.InstalledVersion),
			Fix:    "no action, if the release is " + github.MinGHES.String() + " or later: see it at https://" + h.Name() + "/api/v3/meta"}
	}
	if v.Less(github.MinGHES) {
		return provider.Result{Status: provider.Fail,
			Reason: fmt.Sprintf("GHES %s is version %s; JobVM needs %s or later (the just-in-time runner API)", h.Name(), meta.InstalledVersion, github.MinGHES),
			Fix:    "upgrade GitHub Enterprise Server to " + github.MinGHES.String() + " or later"}
	}
	r := provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("GHES %s, version %s", h.Name(), meta.InstalledVersion)}
	rv := ""
	if g.Install != nil {
		rv = strings.TrimSpace(g.Install.RunnerVersion)
	}
	if want, ok := github.GHESRunnerMin[v]; ok {
		r.Details = append(r.Details, fmt.Sprintf("GHES %s needs actions/runner %s or later", v, want))
		if rv != "" && github.RunnerOlder(rv, want) {
			r.Status = provider.Warn
			r.Reason += fmt.Sprintf("; the setting runner_version %s is older than %s", rv, want)
			r.Fix = "set runner_version to " + want + " or later, and use an image with that runner"
		}
	} else {
		r.Details = append(r.Details, "no known minimum runner version for GHES "+v.String()+"")
	}
	if rv != "" {
		r.Details = append(r.Details, "setting runner_version "+rv+" (an image can have another version)")
	}
	return r
}
