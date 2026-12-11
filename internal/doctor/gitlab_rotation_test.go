// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// The check gitlab.rotation (TM-1, option E): a WARN when the launch is on
// and the token rotation is off.
func TestGitLabRotationCheck(t *testing.T) {
	if StageOf("gitlab.rotation") != GitHub {
		t.Errorf("stage %s, want github", StageOf("gitlab.rotation"))
	}
	run := func(gl *provider.GitLabInstall) provider.Result {
		return glRun(t, &GitLabChecks{Install: &provider.Install{GitLab: gl}}, "gitlab.rotation")
	}
	if r := run(nil); r.Status != provider.Skip {
		t.Errorf("off: %+v", r)
	}
	if r := run(&provider.GitLabInstall{Launch: false, RotateDays: 0}); r.Status != provider.Skip {
		t.Errorf("launch off: %+v", r)
	}
	r := run(&provider.GitLabInstall{Launch: true, RotateDays: 0})
	if r.Status != provider.Warn || !strings.Contains(r.Reason, "rotate_days is 0") || !strings.Contains(r.Fix, "rotate_days") {
		t.Errorf("rotation off: %+v", r)
	}
	if r := run(&provider.GitLabInstall{Launch: true, RotateDays: 7}); r.Status != provider.Pass || !strings.Contains(r.Reason, "7 days") {
		t.Errorf("rotation on: %+v", r)
	}
}
