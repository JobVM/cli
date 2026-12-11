// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// A GitLab job and a GitHub job with the same number are two jobs, and a
// GitLab job counts once.
func TestGitLabJobKey(t *testing.T) {
	if k := GitLabJobKey(380, 11); k != "gl380-11" {
		t.Errorf("key %q", k)
	}
	if k := GitLabJobKey(380, 0); k != "" {
		t.Errorf("key of job 0 %q", k)
	}
	c := &Counter{Store: &provider.MemState{}, TTL: -1}
	// The claim key keeps the job key (no hash).
	if k := c.ItemKey("2026-11", GitLabJobKey(380, 11)); !strings.HasSuffix(k, "/2026-11/gl380-11") {
		t.Errorf("item key %q", k)
	}
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	count(t, c, at, JobKey(11, ""))
	count(t, c, at, GitLabJobKey(380, 11))
	if out, err := c.Count(ctx, at, GitLabJobKey(380, 11), KindVM); err != nil || out != Duplicate {
		t.Errorf("second count %q %v", out, err)
	}
	if n, _ := c.Total(ctx, at); n != 2 {
		t.Errorf("total %d, want 2", n)
	}
}
