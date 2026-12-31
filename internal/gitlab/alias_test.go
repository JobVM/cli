// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import (
	"fmt"
	"strings"
	"testing"
)

// A large CI file with one alias for each job is normal.
func TestScanFileManyAliases(t *testing.T) {
	var b strings.Builder
	b.WriteString(".base: &base\n  tags: [jobvm]\n  script: [make]\n")
	for i := range 500 {
		fmt.Fprintf(&b, "job%d:\n  <<: *base\n", i)
	}
	if _, problems := (&Setup{}).scanFile([]byte(b.String())); len(problems) > 0 {
		t.Fatal(problems)
	}
}
