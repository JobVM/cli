// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package version holds the JobVM release version and the rules that
// compare versions.
//
// One release version covers the controller image, the VM agent (the
// controller embeds it), the jobvm-cache bundle and the jobvm-otelcol
// bundle. The build sets it:
//
//	go build -ldflags "-X github.com/jobvm/cli/internal/version.Version=0.1.0"
//
// See docs/upgrade.md.
package version

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is the release version of this binary. "dev" is a build
// without a version.
var Version = "dev"

// Dev is the version of a build without -ldflags.
const Dev = "dev"

// Get returns Version, or fallback when the binary has no version.
func Get(fallback string) string {
	if Version != "" && Version != Dev {
		return Version
	}
	if fallback != "" {
		return fallback
	}
	return Dev
}

// pseudoRE matches the end of a Go pseudo-version, for example
// "v0.0.0-20261127101500-0123456789ab" or "v1.2.4-0.20261127101500-0123456789ab".
var pseudoRE = regexp.MustCompile(`[-.][0-9]{14}-[0-9a-f]{12}$`)

// FromModule returns the release version of a binary from the version of
// its main module (debug.ReadBuildInfo, Main.Version), without the "v".
// "go install github.com/jobvm/cli/cmd/jobvm@v1.2.3" gives "v1.2.3", so
// the result is "1.2.3". A build from a clean checkout of a release tag
// gives the same. The result is Dev for "(devel)", for an empty string, for
// a pseudo-version (a commit without a release tag) and for a version with
// build metadata (for example "+dirty", a checkout with changes).
func FromModule(v string) string {
	if v == "" || v == "(devel)" || strings.Contains(v, "+") || pseudoRE.MatchString(v) || !strings.HasPrefix(v, "v") {
		return Dev
	}
	if _, err := Parse(v); err != nil {
		return Dev
	}
	return strings.TrimPrefix(v, "v")
}

// Semver is a parsed MAJOR.MINOR.PATCH[-PRE] version.
type Semver struct {
	Major, Minor, Patch int
	Pre                 string
}

// Parse reads "1.2.3", "v1.2.3" or "1.2.3-rc.1". Build metadata (+x) is ignored.
func Parse(s string) (Semver, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	s, _, _ = strings.Cut(s, "+")
	core, pre, hasDash := strings.Cut(s, "-")
	if hasDash && pre == "" {
		return Semver{}, fmt.Errorf("version %q: empty pre-release", s)
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("version %q: want MAJOR.MINOR.PATCH", s)
	}
	var n [3]int
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 || (len(p) > 1 && p[0] == '0') {
			return Semver{}, fmt.Errorf("version %q: %q is not a number", s, p)
		}
		n[i] = x
	}
	return Semver{Major: n[0], Minor: n[1], Patch: n[2], Pre: pre}, nil
}

// Compare returns -1, 0 or 1. A pre-release is lower than its release.
func Compare(a, b Semver) int {
	for _, d := range [][2]int{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case a.Pre == b.Pre:
		return 0
	case a.Pre == "":
		return 1
	case b.Pre == "":
		return -1
	}
	ap := strings.Split(a.Pre, ".")
	bp := strings.Split(b.Pre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] == bp[i] {
			continue
		}
		an, aNum := isDigits(ap[i])
		bn, bNum := isDigits(bp[i])
		switch {
		case aNum && bNum:
			if an < bn {
				return -1
			}
			if an > bn {
				return 1
			}
			// Fall back to length for very large equal values or leading zeros.
			if len(ap[i]) != len(bp[i]) {
				if len(ap[i]) < len(bp[i]) {
					return -1
				}
				return 1
			}
		case aNum:
			return -1
		case bNum:
			return 1
		case ap[i] < bp[i]:
			return -1
		default:
			return 1
		}
	}
	switch {
	case len(ap) < len(bp):
		return -1
	case len(ap) > len(bp):
		return 1
	}
	return 0
}

func isDigits(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// Same tells if two version strings name the same release. "v0.1.0" and
// "0.1.0" are the same. Two strings that do not parse are the same only
// when they are equal.
func Same(a, b string) bool {
	va, ea := Parse(a)
	vb, eb := Parse(b)
	if ea != nil || eb != nil {
		return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
	}
	return Compare(va, vb) == 0
}
