// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

func hasCheck(c *Checker, id string) bool {
	for _, ch := range c.Checks() {
		if ch.ID == id {
			return true
		}
	}
	return false
}

func TestGitLabImage(t *testing.T) {
	srv := statusServer(t, 200)
	img := func(f *fakeAPI, fam string, labels map[string]string) {
		arch := "X86_64"
		if fam == "a" {
			arch = "ARM64"
		}
		f.set("GET", computeAPI+"projects/p1/global/images/family/"+fam, map[string]any{"name": fam + "-1", "status": "READY",
			"architecture": arch, "creationTimestamp": ts(time.Hour), "labels": labels})
	}
	on := map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.com","projects":["a/b"],"launch":true}`}
	off := map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.com","projects":["a/b"],"launch":false}`}

	// Only with gitlab.launch = true.
	if hasCheck(checker(t, healthy(srv.URL), srv, nil), "gcp.gitlab-image") || hasCheck(checker(t, healthy(srv.URL, off), srv, nil), "gcp.gitlab-image") {
		t.Error("the check exists with GitLab off or launch false")
	}
	f := healthy(srv.URL, on)
	if core.StageOf("gcp.gitlab-image") != core.Deployed {
		t.Error("the check is not of the stage deployed")
	}
	img(f, "x", map[string]string{"gitlab-runner": "yes", "image-flavor": "lite"})
	img(f, "a", map[string]string{"gitlab-runner": "yes", "image-flavor": "lite"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.gitlab-image"), provider.Pass, "x-1 has gitlab-runner")

	// The arm64 image counts only when a GitLab tag asks for arm64.
	armTag := func(ch *Checker) *Checker {
		ch.GitLabTags = func(context.Context) ([]string, error) { return []string{"jobvm/cpu=2", "jobvm/arch=arm64"}, nil }
		return ch
	}
	img(f, "a", map[string]string{"gitlab-runner": "no", "image-flavor": "lite"})
	want(t, runCheck(t, armTag(checker(t, f, srv, nil)), "gcp.gitlab-image"), provider.Fail, "a-1 has no gitlab-runner")
	want(t, runCheck(t, armTag(checker(t, f, srv, nil)), "gcp.gitlab-image"), provider.Fail, "jobvm/arch=arm64 ask for arm64")

	img(f, "a", map[string]string{"image-flavor": "full"})
	want(t, runCheck(t, armTag(checker(t, f, srv, nil)), "gcp.gitlab-image"), provider.Fail, "full image")

	img(f, "a", map[string]string{"image-flavor": "lite"})
	want(t, runCheck(t, armTag(checker(t, f, srv, nil)), "gcp.gitlab-image"), provider.Warn, "no label gitlab-runner")

	f.set("GET", computeAPI+"projects/p1/global/images/family/a", &HTTPError{Code: 404, Msg: "family not found"})
	want(t, runCheck(t, armTag(checker(t, f, srv, nil)), "gcp.gitlab-image"), provider.Warn, "cannot read the image")
}

// gcp.gitlab-image: an arm64 image with no gitlab-runner fails only when
// a GitLab tag asks for arm64 (review 2026-11-28 afternoon, finding 13).
// Before, it failed also with x64 tags only.
func TestGitLabImageArm64OnlyWithArmTag(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.com","projects":["a/b"],"launch":true}`})
	f.set("GET", computeAPI+"projects/p1/global/images/family/x", map[string]any{"name": "x-1", "status": "READY",
		"architecture": "X86_64", "creationTimestamp": ts(time.Hour), "labels": map[string]string{"gitlab-runner": "yes"}})
	f.set("GET", computeAPI+"projects/p1/global/images/family/a", map[string]any{"name": "a-1", "status": "READY",
		"architecture": "ARM64", "creationTimestamp": ts(time.Hour), "labels": map[string]string{"gitlab-runner": "no"}})
	tags := func(list []string, err error) *Checker {
		ch := checker(t, f, srv, nil)
		ch.GitLabTags = func(context.Context) ([]string, error) { return list, err }
		return ch
	}
	// x64 tags only: the arm64 image is not used.
	want(t, runCheck(t, tags([]string{"jobvm/cpu=4", "jobvm/cpu=2/ram=8"}, nil), "gcp.gitlab-image"), provider.Pass, "no GitLab runner tag asks for arm64")
	want(t, runCheck(t, tags(nil, nil), "gcp.gitlab-image"), provider.Pass, "a-1 has no gitlab-runner")
	// An arm64 tag: a failure.
	want(t, runCheck(t, tags([]string{"jobvm/cpu=4/arch=arm64"}, nil), "gcp.gitlab-image"), provider.Fail, "ask for arm64")
	// The tags cannot be read: a warning.
	r := runCheck(t, tags(nil, errors.New("no access to the GitLab token secret")), "gcp.gitlab-image")
	want(t, r, provider.Warn, "cannot tell if a GitLab tag asks for arm64")
	if !strings.Contains(r.Reason, "cannot read the GitLab runner tags") {
		t.Errorf("reason %q", r.Reason)
	}
	// With no hook, the check reads the GitLab token secret. The fake has
	// no token secret, so the tags are not known.
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.gitlab-image"), provider.Warn, "no access to the GitLab token secret")
}

// gcp.gitlab-identity: the GitLab VMs have their own service account,
// not the runner service account of the GitHub VMs (review 2026-11-28
// afternoon, finding 8).
func TestGitLabIdentity(t *testing.T) {
	srv := statusServer(t, 200)
	on := map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.com","projects":["a/b"],"launch":true}`}
	off := map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.com","projects":["a/b"],"launch":false}`}
	runner := map[string]any{"name": "JOBVM_RUNNER_SA", "value": "jobvm-runner@p1.iam.gserviceaccount.com"}
	if hasCheck(checker(t, healthy(srv.URL), srv, nil), "gcp.gitlab-identity") || hasCheck(checker(t, healthy(srv.URL, off), srv, nil), "gcp.gitlab-identity") {
		t.Error("the check exists with GitLab off or launch false")
	}
	if core.StageOf("gcp.gitlab-identity") != core.Deployed {
		t.Error("the check is not of the stage deployed")
	}
	gl := func(v string) map[string]any { return map[string]any{"name": "JOBVM_GITLAB_RUNNER_SA", "value": v} }
	want(t, runCheck(t, checker(t, healthy(srv.URL, on, runner, gl("jobvm-gitlab-runner@p1.iam.gserviceaccount.com")), srv, nil), "gcp.gitlab-identity"),
		provider.Pass, "the GitLab VMs use jobvm-gitlab-runner@")
	want(t, runCheck(t, checker(t, healthy(srv.URL, on, runner), srv, nil), "gcp.gitlab-identity"), provider.Warn, "no JOBVM_GITLAB_RUNNER_SA")
	want(t, runCheck(t, checker(t, healthy(srv.URL, on, runner, gl("jobvm-runner@p1.iam.gserviceaccount.com")), srv, nil), "gcp.gitlab-identity"),
		provider.Fail, "is the runner service account")
}

// The GitLab setting of the doctor has spot_retry (the check
// gitlab.retry-user runs only with it).
func TestGitLabFactsSpotRetry(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"url":"https://gitlab.com","projects":["a/b"],"spot_retry":true}`: true,
		`{"url":"https://gitlab.com","projects":["a/b"]}`:                   false,
	} {
		f := &Facts{Env: map[string]string{"JOBVM_GITLAB": raw}}
		if g := f.GitLab(nil); g == nil || g.SpotRetry != want {
			t.Errorf("%s: %+v, want SpotRetry %v", raw, g, want)
		}
	}
}
