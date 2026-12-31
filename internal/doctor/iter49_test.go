// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"
)

func TestIter49RepoAPIPathAndNextStep(t *testing.T) {
	if got, err := repoAPIPath("acme/app"); err != nil || got != "acme/app" {
		t.Fatalf("repoAPIPath(acme/app) = %q, %v", got, err)
	}
	for _, bad := range []string{"", "acme", "acme/app/extra", "../app", "acme/..", "acme/.", "acme/app?x=1", "acme/app#frag", `acme\app`} {
		if _, err := repoAPIPath(bad); err == nil {
			t.Errorf("repoAPIPath(%q): want error", bad)
		}
	}
	if got := NextStep(nil, nil, StepContext{}); got != "" {
		t.Errorf("NextStep(nil) = %q, want empty", got)
	}
}
