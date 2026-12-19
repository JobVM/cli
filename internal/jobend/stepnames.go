// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The step ID to step name map from the runner worker diagnostic log:
// the guest attribute jobvm/stepnames (startup.sh, block "jobvm step
// names"; opt-in via Terraform insights_step_names). The controller
// writes it to job.timeline (details.step_names) and populates
// HealthStep.Name in details.health only when the VM had the opt-in
// metadata jobvm-step-names=true.
//
// A guest is not trusted: job code with sudo can write the attribute.
// The parser limits the size, JSON shape, entry count, ID length and
// name length, and drops invalid entries.

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/jsonguard"
)

// AttrStepNames is the guest attribute of the step name map.
const AttrStepNames = "jobvm/stepnames"

// DetailStepNames is the details key of job.timeline with the step map.
const DetailStepNames = "step_names"

// The limits of the step name parser.
const (
	// maxStepNamesBytes is the largest value (the agent limit is 8 KiB).
	maxStepNamesBytes = 8 << 10
	// MaxStepNames is the most mapped steps of one job.
	MaxStepNames = maxHealthSteps
	// MaxStepName is the longest step display name in bytes.
	MaxStepName = 128
)

var stepNamesShape = jsonguard.Limits{MaxDepth: 3, MaxContainers: 10, MaxValues: 500}

// ParseStepNames reads the guest attribute jobvm/stepnames. It returns
// nil for an empty, oversized, malformed or empty-map value.
func ParseStepNames(v string) map[string]string {
	if v == "" || len(v) > maxStepNamesBytes || jsonguard.Check(v, stepNamesShape) != nil {
		return nil
	}
	var raw struct {
		V     int               `json:"v"`
		Steps map[string]string `json:"steps"`
	}
	if err := json.Unmarshal([]byte(v), &raw); err != nil || raw.V != 1 || len(raw.Steps) == 0 {
		return nil
	}
	out := make(map[string]string, min(len(raw.Steps), MaxStepNames))
	for _, k := range slices.Sorted(maps.Keys(raw.Steps)) {
		if len(out) >= MaxStepNames {
			break
		}
		if !validStepID(k) {
			continue
		}
		name := strings.TrimSpace(printable(raw.Steps[k], MaxStepName))
		if name == "" {
			continue
		}
		out[k] = name
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
