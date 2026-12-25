// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"slices"
	"strings"
	"testing"
)

func TestAdviceOf(t *testing.T) {
	f := Finding{Rule: "same_error", Kind: "same_error", Title: "3 jobs failed (error_sig)", Scope: Scope{Repo: "acme/web", Key: "error:0123456789abcdef"},
		Detail:   `3 jobs failed with one error (the line is normalized: "exit code \"N\" of PATH"). More.`,
		Evidence: []Evidence{{Name: "jobs", Value: 3}}, Change: Change{Text: "Find the cause (error_shape; job_facts)."}, Confidence: Medium}
	a := AdviceOf(f)
	if a.Headline != "3 jobs failed with the same error" || a.Where != "acme/web" || a.Error != `exit code "N" of PATH` || len(a.Steps) != 3 ||
		a.Jobs["error"] != "0123456789abcdef" || a.Jobs["repo"] != "acme/web" || a.Jobs["view"] != "failed" {
		t.Errorf("same_error: %+v", a)
	}
	f.Confidence = Low
	if b := AdviceOf(f); slices.Equal(a.Steps, b.Steps) || !strings.Contains(b.Steps[1], "does not tell the cause") {
		t.Errorf("low confidence: %v", b.Steps)
	}
	if a := AdviceOf(Finding{Kind: "runner_idle", Title: "112 VMs ran without a job (runner_idle)", Evidence: []Evidence{{Name: "vms", Value: 112}}}); a.Headline != "112 VMs waited and got no job" || a.Where != "The whole install" {
		t.Errorf("runner_idle: %+v", a)
	}
	// A kind of a newer controller.
	if a := AdviceOf(Finding{Kind: "new_kind", Title: "Title", Change: Change{Text: "Do this. Then do that."}}); a.Headline != "Title" || len(a.Steps) != 2 {
		t.Errorf("unknown kind: %+v", a)
	}
}

func TestSmallSaving(t *testing.T) {
	for _, c := range []struct {
		s    Saving
		want bool
	}{
		{Saving{Basis: "measured", USD30d: 0.049, Minutes30d: 9.9}, true},
		{Saving{Basis: "measured", USD30d: 0.05}, false},
		{Saving{Basis: "measured", Minutes30d: 10}, false},
		{Saving{Basis: "no_data"}, false}, // not known is not small
		{Saving{}, false},
	} {
		if got := c.s.Small(); got != c.want {
			t.Errorf("%+v: %v", c.s, got)
		}
	}
}
