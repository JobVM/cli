// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"testing"
)

func TestHardeningLabels(t *testing.T) {
	// docs/auto-mode.md: a serverless runner takes the fallback of cpu=auto.
	// An empty zone is the zone of an empty expression.
	for _, l := range []string{"jobvm/runtime=serverless/cpu=auto", "jobvm/runtime=serverless/cpu=2/cpu=auto", "jobvm/zone="} {
		if _, err := Parse([]string{l}); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
	}
	if _, err := Parse([]string{"jobvm/extras= no-gpu "}); err != nil {
		t.Fatalf("expected trimmed extras= no-gpu to parse, got %v", err)
	}
	if _, err := Parse([]string{"jobvm/zone=us_central1!"}); err == nil {
		t.Fatal("expected invalid zone syntax to be rejected")
	}
}
