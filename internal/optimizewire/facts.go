// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import "time"

// SourceJobFacts identifies a FactsReport computed from job_facts and
// step_facts.
const SourceJobFacts = "job_facts"

// DefaultFactsDays, MaxFactsDays and MaxFactsLimit bound the
// GET /console/api/insights/findings endpoint.
const (
	DefaultFactsDays = 17
	MaxFactsDays     = 90
	MaxFactsLimit    = 200
)

// FactsReport is the ranked result returned by
// GET /console/api/insights/findings for one time window.
type FactsReport struct {
	Source      string    `json:"source"`
	Since       time.Time `json:"since"`
	Until       time.Time `json:"until"`
	Jobs        int       `json:"jobs"`
	Steps       int       `json:"steps"`
	BytesBilled int64     `json:"bytes_billed"`
	Truncated   bool      `json:"truncated"`
	Findings    []Finding `json:"findings"`
}
