// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package version

import (
	_ "embed"
	"strings"
	"time"
)

// releasedDates has one line for each public release: the version and its date.
// scripts/release-dates.sh makes it from CHANGELOG.md (go generate ./cmd/jobvm).
//
//go:embed released.txt
var releasedDates string

// Released is the release date of the version v (UTC). Zero: this build has no
// date for v, for example because v is not a release.
func Released(v string) time.Time {
	v = strings.TrimPrefix(strings.TrimPrefix(v, "jobvm "), "v")
	for l := range strings.Lines(releasedDates) {
		if name, day, ok := strings.Cut(strings.TrimSpace(l), " "); ok && name == v {
			at, _ := time.Parse(time.DateOnly, day)
			return at
		}
	}
	return time.Time{}
}
