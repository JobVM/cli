// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package capadvice holds the stored form of the capacity advice
// (docs/capacity-advice.md): the state key, the entry states and the
// snapshot. The launcher writes the snapshot. The doctor of the jobvm CLI
// reads it.
//
// The package has only types and constants. The refresh and the plan code
// stay in internal/launcher, so that the jobvm CLI can read the snapshot
// without the closed launcher (docs/design/cli-split-2026-11.md).
package capadvice

import "time"

// StateKey is the StateStore key of the shared advice snapshot.
const StateKey = "capacity-advice"

// DefaultInterval is the default time between two refreshes.
const DefaultInterval = 10 * time.Minute

// The states of an Entry.
const (
	Scored     = "scored"      // the answer put VMs in the zone
	Absent     = "absent"      // the answer put no VM in the zone
	NotOffered = "not_offered" // the zone does not offer the machine type
)

// Entry is the advice for one region, zone and machine type.
type Entry struct {
	Region      string `json:"region"`
	Zone        string `json:"zone"`
	MachineType string `json:"machine_type"`
	Family      string `json:"family,omitempty"`
	State       string `json:"state"` // Scored, Absent or NotOffered
	// Score is the obtainability (0.0 to 1.0) of the machine type in the
	// region. It is 0 for a zone that is not Scored.
	Score float64 `json:"score"`
	// Obtainability is the score of the answer for the region, also for
	// an Absent zone.
	Obtainability float64 `json:"obtainability,omitempty"`
	// UptimeSec is the estimated uptime in seconds; 0: not known.
	UptimeSec int64 `json:"uptime_s,omitempty"`
	// VMs is the number of VMs that the answer put in the zone.
	VMs  int       `json:"vms,omitempty"`
	Read time.Time `json:"read"` // the time of the call
}

// Snapshot is the cache: the value of StateKey.
type Snapshot struct {
	Updated time.Time `json:"updated"` // the end of the last refresh
	// Status is the result of the last refresh: ok, partial (some calls
	// failed), denied (no permission) or error (all calls failed).
	Status string `json:"status"`
	Error  string `json:"error,omitempty"` // the first error of the last refresh (no secret)
	Calls  int    `json:"calls"`           // the advice calls of the last refresh
	// Interval is the refresh interval of the writer (for the doctor).
	Interval string  `json:"interval,omitempty"`
	Entries  []Entry `json:"entries"`
}
