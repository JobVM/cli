// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The AWS to GCP family map of the RunsOn family= key. The map goes by the
// class of the AWS family (general, compute, memory, burstable, storage),
// and by the CPU maker (AMD, Intel, Graviton). The generation number is not
// used. docs/runson-compat.md has the same table.

// gcpFamilies are the JobVM machine families (README "Label keys"). In a
// RunsOn label, these names keep their GCP meaning. Thus c3 and c4 are
// the GCP families, not the old AWS families.
var gcpFamilies = map[string]bool{
	"e2": true, "n1": true, "n2": true, "n2d": true, "t2d": true, "c3": true, "c3d": true,
	"n4": true, "c4": true, "c4d": true, "t2a": true, "c4a": true, "n4d": true, "n4a": true,
}

// awsClass is the class of an AWS family prefix.
var awsClass = map[string]string{
	"m": "general", "a": "general",
	"c": "compute", "z": "compute", "hpc": "compute",
	"r": "memory", "x": "memory", "u": "memory",
	"t": "burstable",
	"i": "storage", "im": "storage", "is": "storage", "d": "storage", "h": "storage",
}

// gcpByClass: class -> maker -> GCP families. Maker "" means not given
// (for example "m8" matches m8a, m8i and m8g).
var gcpByClass = map[string]map[string][]string{
	"general":   {"amd": {"n2d", "c3d"}, "intel": {"n2", "n4"}, "": {"n2d", "n2", "n4"}, "arm": {"c4a"}},
	"compute":   {"amd": {"c3d", "c4d"}, "intel": {"c3", "c4"}, "": {"c3d", "c3", "c4d", "c4"}, "arm": {"c4a"}},
	"memory":    {"amd": {"n2d", "c3d"}, "intel": {"n2", "c3"}, "": {"n2d", "n2", "c3d"}, "arm": {"c4a"}},
	"burstable": {"amd": {"e2", "t2d"}, "intel": {"e2", "t2d"}, "": {"e2", "t2d"}, "arm": {"t2a", "c4a"}},
	"storage":   {"amd": {"n2d", "c3d"}, "intel": {"n2", "c3"}, "": {"n2d", "c3d"}, "arm": {"c4a"}},
}

// awsGPU maps AWS GPU families to the JobVM gpu= kind.
var awsGPU = map[string]string{
	"g4dn": "t4", "g5g": "t4", "g5": "l4", "g6": "l4", "g6e": "l4", "g6f": "l4", "gr6": "l4",
	"p4d": "a100", "p4de": "a100-80gb", "p5": "h100", "p5e": "h100", "p5en": "h100",
}

var awsFamilyRe = regexp.MustCompile(`^([a-z]+?)(\d+)([a-z]*)$`)

// familyMap is the result of mapFamilies.
type familyMap struct {
	families []string
	arch     string // "arm64" when each AWS family is Graviton; else ""
	cpu      int    // vCPU count of an exact instance type (c8a.large is 2); 0: none
	gpu      string
	localSSD bool // a family with local NVMe (i4i, m8id, c6gd)
	notes    []Note
}

// mapFamilies maps the RunsOn family= value. archHint is the arch of the
// job ("" when the job does not say). An unknown family is left out with
// a note: the job then gets the default families.
func mapFamilies(v, archHint string) familyMap {
	var m familyMap
	allArm, nAWS, nSized := true, 0, 0
	for _, raw := range strings.Split(strings.ToLower(v), "+") {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		base := strings.TrimSuffix(tok, "*")
		if gcpFamilies[base] {
			m.add(tok)
			allArm = false
			continue
		}
		size := ""
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base, size = base[:i], strings.TrimSuffix(base[i+1:], "*")
		}
		base = strings.TrimSuffix(base, "*")
		if i := strings.IndexByte(base, '-'); i >= 0 {
			base = base[:i] // m8i-flex, u7i-12tb
		}
		if k := awsGPU[base]; k != "" {
			m.gpu = k
			m.notes = append(m.notes, Note{"family-gpu-" + base, fmt.Sprintf("family=%s maps to gpu=%s", base, k)})
			allArm = false
			continue
		}
		sm := awsFamilyRe.FindStringSubmatch(base)
		class := ""
		if sm != nil {
			class = awsClass[sm[1]]
		}
		if class == "" {
			m.notes = append(m.notes, Note{"family-unknown-" + base,
				fmt.Sprintf("family=%s has no GCP match; the job uses cpu, ram and the default families", base)})
			allArm = false
			continue
		}
		nAWS++
		attrs := sm[3]
		maker := ""
		switch {
		case strings.Contains(attrs, "g"):
			maker = "arm"
		case strings.Contains(attrs, "a"):
			maker = "amd"
		case strings.Contains(attrs, "i"):
			maker = "intel"
		}
		if sm[1] == "a" {
			maker = "arm" // a1: the first Graviton
		}
		if maker != "arm" {
			allArm = false
		}
		// A family without a maker follows the job arch. An x64 family in
		// an arm64 job fails in the machine check, as it fails in RunsOn.
		if maker == "" && archHint == "arm64" {
			maker = "arm"
		}
		if class == "storage" || strings.Contains(attrs, "d") {
			m.localSSD = true
		}
		for _, f := range gcpByClass[class][maker] {
			m.add(f)
		}
		if n := sizeCPU(size); n > 0 {
			m.cpu = n
			nSized++
		}
	}
	if nSized != 1 {
		m.cpu = 0 // several exact types: no single vCPU count
	}
	if nAWS > 0 && allArm {
		m.arch = "arm64"
	}
	return m
}

func (m *familyMap) add(f string) {
	if !slices.Contains(m.families, f) {
		m.families = append(m.families, f)
	}
}

// sizeCPU returns the vCPU count of an AWS size: large is 2, xlarge is 4,
// Nxlarge is 4N. Other sizes (medium, metal, a wildcard) give 0.
func sizeCPU(size string) int {
	switch {
	case size == "large":
		return 2
	case size == "xlarge":
		return 4
	case strings.HasSuffix(size, "xlarge"):
		n, err := strconv.Atoi(strings.TrimSuffix(size, "xlarge"))
		if err == nil && n > 0 && n <= 104 {
			return 4 * n
		}
	}
	return 0
}
