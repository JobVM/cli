// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The step ID to step name map from the runner worker diagnostic log:
// the guest attribute jobvm/stepnames (startup.sh, block "jobvm step
// names"; opt-in via Terraform insights_step_names). An ID can have the
// suffix "#N" of the eBPF plugin (for example a post step, which has the
// ID of its main step); an older agent sends no such ID. The controller
// writes it to job.timeline (details.step_name_list) and populates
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

// DetailStepNameList is the details key of job.timeline with the step
// names (StepNameList). Up to 1.2.0, the event had an object with the step
// IDs as keys (step_names). Each key of an object is a column in the table
// of the BigQuery sink, and a workflow chooses the step IDs.
const DetailStepNameList = "step_name_list"

// StepName is one step of StepNameList.
type StepName struct {
	Step string `json:"step"`
	Name string `json:"name"`
}

// StepNameList returns the names of ParseStepNames, sorted by step ID.
func StepNameList(names map[string]string) []StepName {
	out := make([]StepName, 0, len(names))
	for _, k := range slices.Sorted(maps.Keys(names)) {
		out = append(out, StepName{Step: k, Name: names[k]})
	}
	return out
}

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
