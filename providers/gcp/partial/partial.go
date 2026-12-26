// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package partial reads the marks of a Compute Engine list that is not
// complete.
//
// The Go client library sends the header X-Goog-Api-Version: 2026-09-01. In
// this API version, an aggregated list gives a partial answer by default
// when a zone is unreachable, with the HTTP status 200. A request without
// the header (the doctor, jobvm status) gets the /v1 behavior: the full list
// can fail, unless the request has returnPartialSuccess=true. Thus each
// reader of a list looks at the marks. An absent VM of a silent zone is
// "not known", never "gone".
package partial

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/jobvm/cli/provider"
)

// UnknownZone is the name in Silent when the answer names no zone.
const UnknownZone = provider.UnknownZone

// ZoneSilent tells if the warning code of one zone says that its resources
// are not in the list. The warning "replaces the list of instances when the
// list is empty" (API reference). Only NO_RESULTS_ON_PAGE tells that the
// zone has none. Another code, also an unknown one, counts as no answer.
func ZoneSilent(code string) bool { return code != "" && code != "NO_RESULTS_ON_PAGE" }

// listPartial tells if the warning of the full list says that resources can
// be missing. It can also be only a notice, so an unknown code does not
// count.
func listPartial(code string) bool {
	return code == "UNREACHABLE" || code == "PARTIAL_SUCCESS" || code == "LIST_OVERHEAD_QUOTA_EXCEED"
}

// Page is the part of one page of an aggregated list that has the marks.
type Page struct {
	Unreachables []string
	Warning      string            // the code of the warning of the list
	Zones        map[string]string // a key of items ("zones/ZONE") -> its warning code
}

// Silent returns the names of the zones that gave no answer, sorted. ours
// tells if the install can have VMs in a zone. A silent region gives the
// name of the region, and a scope with another form is an
// unknown zone (fail safe).
func (p Page) Silent(ours func(zone string) bool) []string {
	var out []string
	note := func(scope string) {
		name := path.Base(scope)
		switch path.Base(path.Dir(scope)) {
		case "zones":
			if !ours(name) {
				return
			}
		case "regions":
			if !ours(name + "-") {
				return
			}
		default:
			name = UnknownZone
		}
		out = append(out, name)
	}
	named := len(p.Unreachables) > 0
	for _, s := range p.Unreachables {
		note(s)
	}
	for s, code := range p.Zones {
		if ZoneSilent(code) {
			named = true
			note(s)
		}
	}
	if !named && listPartial(p.Warning) {
		out = append(out, UnknownZone)
	}
	return Merge(nil, out)
}

// Merge returns the names of a and b, sorted, each one time.
func Merge(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// InRegion tells if VMs of region can be missing when name is silent. A
// name that is no zone and no region counts for each region.
func InRegion(name, region string) bool {
	return name == region || strings.HasPrefix(name, region+"-") || !zoneRE.MatchString(name) && !regionRE.MatchString(name)
}

var (
	regionRE = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
	zoneRE   = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+-[a-z0-9]+$`)
)
