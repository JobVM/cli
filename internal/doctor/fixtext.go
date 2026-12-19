// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"regexp"
	"strings"
)

// fixNames matches a text that names a command, a variable, a role, a check
// or a document. A fix text must match it (fixtext_test.go).
var fixNames = regexp.MustCompile("(docs/|\\.md\\b|\\.tf\\b|`|\\b[A-Z][A-Z0-9]*_[A-Z0-9_]+\\b|\\b[a-z]+_[a-z_]+\\b|" +
	"\\broles/|\\bjobvm \\w+|\\bterraform\\b|\\bgcloud\\b|\\bgh \\w+|\\bincus\\b|\\bdocker\\b|\\bsystemctl\\b|" +
	"\\bjournalctl\\b|\\bchmod\\b|\\bgsutil\\b|\\bcurl\\b|\\bbq\\b|\\bgcp\\.[a-z-]+|\\bgh\\.[a-z-]+|https?://)")

// FixNamesAction tells if a fix text is not empty and names a command, a
// variable, a role, a check ID or a document.
func FixNamesAction(fix string) bool {
	return strings.TrimSpace(fix) != "" && fixNames.MatchString(fix)
}
