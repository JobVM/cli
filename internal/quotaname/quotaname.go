// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package quotaname has the one readable name of each cloud quota, for the
// console, the CLI and the texts of the checks: "N2D vCPUs, us-central1".
// The JSON fields and the commands keep the names of Google ("N2D_CPUS",
// "N2D-CPUS-per-project-region").
package quotaname

import (
	"regexp"
	"strings"
)

var fixed = map[string]string{
	"CPUS":                     "E2 and N1 vCPUs",
	"PREEMPTIBLE_CPUS":         "Spot vCPUs",
	"CPUS_ALL_REGIONS":         "vCPUs, all regions",
	"GPUS_ALL_REGIONS":         "GPUs, all regions",
	"INSTANCES":                "Number of VMs",
	"IMAGES":                   "Number of images",
	"IN_USE_ADDRESSES":         "IP addresses",
	"SSD_TOTAL_GB":             "SSD disk space",
	"DISKS_TOTAL_GB":           "Standard disk space",
	"HDB_TOTAL_GB":             "Hyperdisk space",
	"HDB_TOTAL_IOPS":           "Hyperdisk operations",
	"HDB_TOTAL_THROUGHPUT":     "Hyperdisk throughput",
	"LOCAL_SSD_TOTAL_GB":       "Local SSD space",
	"PREEMPTIBLE_LOCAL_SSD_GB": "Spot Local SSD space",
}

// Of is the name of a quota metric ("N2D_CPUS") or of a quota ID without its
// scope ("N2D-CPUS", "CPUS-PER-VM-FAMILY C4A"). A quota that is not known
// keeps its name.
func Of(metric string) string {
	id, dim, _ := strings.Cut(metric, " ")
	m := strings.ReplaceAll(id, "-", "_")
	if n := fixed[m]; n != "" {
		return n
	}
	switch m {
	case "CPUS_PER_VM_FAMILY":
		return strings.TrimSpace(dim + " vCPUs")
	case "GPUS_PER_GPU_FAMILY":
		return strings.TrimSpace(gpu(dim) + " GPUs")
	case "LOCAL_SSD_TOTAL_GB_PER_VM_FAMILY":
		return strings.TrimSpace("Local SSD space of " + dim)
	}
	if f, ok := strings.CutSuffix(m, "_CPUS"); ok {
		return f + " vCPUs"
	}
	if f, ok := strings.CutSuffix(m, "_GPUS"); ok {
		if g, spot := strings.CutPrefix(f, "PREEMPTIBLE_"); spot {
			return "Spot " + gpu(g) + " GPUs"
		}
		return gpu(f) + " GPUs"
	}
	return metric
}

func gpu(s string) string { return strings.ReplaceAll(strings.TrimPrefix(s, "NVIDIA_"), "_", " ") }

// place is a region or a zone.
const place = `[a-z]+-[a-z]+[0-9]+(?:-[a-z])?`

// inText finds a quota of Google in a text. The names CPUS, INSTANCES and
// IMAGES are also words of a sentence, so they count only with a place.
var inText = regexp.MustCompile(`(?:\b(?:CPUS|GPUS|LOCAL-SSD-TOTAL-GB)-PER-(?:VM|GPU)-FAMILY [A-Z0-9_]+|` +
	`\b(?:PREEMPTIBLE[-_])?NVIDIA_[A-Z0-9_]+_GPUS|\bNVIDIA-[A-Z0-9-]+-GPUS|\b[A-Z][A-Z0-9]*[-_]CPUS|\b[CG]PUS[-_]ALL[-_]REGIONS|\bPREEMPTIBLE[-_]LOCAL[-_]SSD[-_]GB|` +
	`\bLOCAL[-_]SSD[-_]TOTAL[-_]GB|\bIN[-_]USE[-_]ADDRESSES|\b(?:SSD|DISKS|HDB)[-_]TOTAL[-_]GB|\bHDB[-_]TOTAL[-_](?:IOPS|THROUGHPUT))(?:(?: in)? ` + place + `\b)?|` +
	`\b(?:CPUS|INSTANCES|IMAGES)(?: in)? ` + place + `\b`)

var atPlace = regexp.MustCompile(`(?: in)? (` + place + `)$`)

// Text replaces each quota name of Google in a text: "N2D_CPUS in
// us-central1" becomes "N2D vCPUs, us-central1". A quota ID in a command
// ("N2D-CPUS-per-project-region") stays.
func Text(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range inText.FindAllStringIndex(s, -1) {
		if m[1] < len(s) && strings.ContainsRune("-_=", rune(s[m[1]])) || m[0] > 0 && strings.ContainsRune("-=/", rune(s[m[0]-1])) {
			continue
		}
		q, at := s[m[0]:m[1]], ""
		if p := atPlace.FindStringSubmatch(q); p != nil {
			q, at = q[:len(q)-len(p[0])], ", "+p[1]
		}
		between := s[last:m[0]]
		if last > 0 && between == ", " {
			between = " and " // the names have a comma
		}
		b.WriteString(between + Of(q) + at)
		last = m[1]
	}
	return b.String() + s[last:]
}
