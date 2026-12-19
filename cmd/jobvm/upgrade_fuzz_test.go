// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzParseChangelog: ParseChangelog never panics, and each release it
// returns has a version that is not "unreleased" or internal, and a body
// without surrounding space. between never panics on the result.
func FuzzParseChangelog(f *testing.F) {
	f.Add("# Changelog\n\n## [Unreleased]\n\n- x\n\n## [1.0.0] - 2026-12-16\n\n### Added\n- a\n\n### Upgrade notes\n- n\n\n[1.0.0]: https://example.com\n")
	f.Add("## [0.1.0-internal] - 2026-01-01\n- x\n## [0.2.0]\n")
	f.Add("## []\n## [a]] - \n## [1.0.0] -  \n")
	f.Add("### Upgrade notes\n## [1.0.0]\n### upgrade NOTES\n\r\n")
	f.Fuzz(func(t *testing.T, text string) {
		rs := ParseChangelog(text)
		for _, r := range rs {
			if strings.EqualFold(r.Version, "unreleased") || internalSection(r.Version) {
				t.Fatalf("release %q must be skipped", r.Version)
			}
			if r.Body != strings.TrimSpace(r.Body) || r.Notes != strings.TrimSpace(r.Notes) {
				t.Fatalf("release %q: body or notes not trimmed", r.Version)
			}
			if !strings.Contains(r.Body, r.Notes) {
				t.Fatalf("release %q: notes are not part of the body", r.Version)
			}
		}
		_ = between(rs, "0.1.0", "1.0.0")
		_ = between(rs, "", "99.0.0")
	})
}
