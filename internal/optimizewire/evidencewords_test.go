// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestEvidenceWords: each evidence name of the rules has readable words, and
// two names of one rule file with the same unit do not get the same words.
func TestEvidenceWords(t *testing.T) {
	for in, want := range map[string]string{"hit_rate_pct": "hit rate", "queue_p50_s": "queue, median", "agent_jobs": "agent jobs",
		"job_p50_min": "job, median", "jobs_30d": "jobs, 30 days", "size_npm_p95_gb": "size npm, 95 % of jobs", "agent_cancelled_usd": "agent cancelled cost"} {
		if got := EvidenceWords(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	needSourceRepo(t)
	files, _ := filepath.Glob("../optimize/*.go")
	name := regexp.MustCompile(`Name: "([a-z_0-9]+[a-z0-9])"`)
	unit := regexp.MustCompile(`_(s|ms|min|pct|gb|mb|usd)(_|$)`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]string{}
		for _, m := range name.FindAllStringSubmatch(string(b), -1) {
			w := EvidenceWords(m[1])
			if strings.Contains(w, "_") || w == "" {
				t.Errorf("%s: %q", m[1], w)
			}
			w += unit.FindString(m[1]) // the unit is next to the value
			if o := seen[w]; o != "" && o != m[1] {
				t.Errorf("%s: %s and %s are both %q", filepath.Base(f), o, m[1], w)
			}
			seen[w] = m[1]
			n++
		}
	}
	if len(files) > 0 && n < 100 {
		t.Errorf("only %d names: the test does not find them", n)
	}
}

// needSourceRepo skips a test that reads the files of the rules when it
// runs in the CLI mirror. In the source repository a missing file still
// fails the test.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("../../../controller/go.mod"); err != nil {
		t.Skip("not in the JobVM source repository (the CLI mirror has no rules)")
	}
}
