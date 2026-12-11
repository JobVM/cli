// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
)

// The launch settings of JOBVM_GITLAB (design phase 4).
func TestParseConfigLaunch(t *testing.T) {
	c, err := gitlab.ParseConfig(`{"projects":["acme/web"]}`)
	if err != nil || c.Launch || c.WaitTimeoutS != 0 || c.CacheBucket != "" {
		t.Fatalf("defaults %+v %v", c, err)
	}
	c, err = gitlab.ParseConfig(`{"projects":["acme/web"],"launch":true,"wait_timeout_s":300,"cache_bucket":"acme-gitlab-cache"}`)
	if err != nil || !c.Launch || c.WaitTimeoutS != 300 || c.CacheBucket != "acme-gitlab-cache" {
		t.Fatalf("launch %+v %v", c, err)
	}
	for _, bad := range []string{`"wait_timeout_s":5`, `"wait_timeout_s":3601`, `"cache_bucket":"Bad_Bucket"`} {
		if _, err := gitlab.ParseConfig(`{"projects":["acme/web"],` + bad + `}`); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

// TargetOf gives the place of the runner: the longest group, else the
// project.
func TestConfigTargetOf(t *testing.T) {
	c, err := gitlab.ParseConfig(`{"projects":["acme/web"],"groups":["tools","tools/sub"]}`)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]gitlab.Target{
		"acme/web":      {Type: gitlab.ProjectRunner, Path: "acme/web"},
		"tools/a":       {Type: gitlab.GroupRunner, Path: "tools"},
		"tools/sub/cli": {Type: gitlab.GroupRunner, Path: "tools/sub"},
		"Tools/Sub/cli": {Type: gitlab.GroupRunner, Path: "tools/sub"},
	}
	for p, want := range cases {
		if got := c.TargetOf(p); got != want {
			t.Errorf("TargetOf(%q) = %+v, want %+v", p, got, want)
		}
	}
}

func TestRefProtectedAndMergeRequest(t *testing.T) {
	f := gitlabtest.New()
	defer f.Close()
	f.Projects["acme/web"] = 380
	f.Protected["380 branch main"] = true
	f.Protected["380 branch release/1"] = true
	f.Protected["380 tag v1"] = true
	f.Unknown["380 branch gone"] = true
	f.MRs["380 5"] = gitlabtest.MR{Source: 999, Target: 380}
	c := &gitlab.Client{BaseURL: f.URL()}
	ctx := context.Background()
	cases := []struct {
		ref  string
		tag  bool
		want bool
	}{
		{"main", false, true},
		{"release/1", false, true}, // a "/" in the name
		{"feature", false, false},
		{"v1", true, true},
		{"v1", false, false}, // a branch with the name of a tag
		{"v2", true, false},
	}
	for _, k := range cases {
		got, err := c.RefProtected(ctx, "380", k.ref, k.tag)
		if err != nil || got != k.want {
			t.Errorf("RefProtected(%q, tag %v) = %v %v, want %v", k.ref, k.tag, got, err, k.want)
		}
	}
	if _, err := c.RefProtected(ctx, "acme/web", "gone", false); !gitlab.IsNotFound(err) {
		t.Errorf("a ref that is gone: %v", err)
	}
	mr, err := c.MergeRequest(ctx, "acme/web", 5)
	if err != nil || mr.SourceProjectID != 999 || mr.TargetProjectID != 380 || mr.IID != 5 {
		t.Errorf("merge request %+v %v", mr, err)
	}
	if _, err := c.MergeRequest(ctx, "380", 6); !gitlab.IsNotFound(err) {
		t.Errorf("a merge request that does not exist: %v", err)
	}
	if n := f.Count("GET /projects/:id/repository/branches/:name"); n != 5 {
		t.Errorf("branch reads %d", n)
	}
	if !strings.HasPrefix(f.URL(), "http://") {
		t.Errorf("url %s", f.URL())
	}
}

// The jobs API fields of the launch and the job end.
func TestJobFields(t *testing.T) {
	if !gitlab.Done("success") || !gitlab.Done("canceled") || gitlab.Done("running") || gitlab.Done("pending") {
		t.Error("Done")
	}
	var j gitlab.Job
	if !j.Started().IsZero() || !j.Finished().IsZero() {
		t.Error("the zero job has times")
	}
}
