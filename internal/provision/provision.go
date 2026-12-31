// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package provision keeps the shared state of two reliability signals of
// the controller (docs/architecture.md, "Launch brake" and "Provisioning
// failures"):
//
//   - The launch brake: new VMs got no jobs from GitHub for a while (for
//     example during a GitHub incident), so the controller starts few new
//     VMs until GitHub assigns a job again.
//   - The provisioning failures: jobs for which the controller could not
//     get a VM after all its retries. GitHub has no API to fail a queued
//     job, so the controller writes them here for the doctor and the
//     console, and posts a check run when the App may.
//
// The server writes the state; the doctor (gcp.provisioning) and the
// console read it. The values hold no secret and no job log text.
package provision

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jobvm/cli/provider"
)

// BrakeKey is the state key of the launch brake of an environment.
func BrakeKey(env string) string { return "brake/" + env + "/state" }

// FailuresKey is the state key of the recent provisioning failures.
func FailuresKey(env string) string { return "provision/" + env + "/recent" }

// MaxFailures is the number of failures that the state keeps.
const MaxFailures = 20

// Brake is the shared state of the launch brake.
type Brake struct {
	On bool `json:"on"`
	// Since is the time when the brake went on (On) or off (not On).
	Since time.Time `json:"since,omitzero"`
	// Launches is the number of new VMs that got no job (the trip count).
	Launches int `json:"launches,omitempty"`
	// LastAssign is the newest time when GitHub assigned a job to a
	// runner of this install, as one controller instance saw it.
	LastAssign time.Time `json:"last_assign,omitzero"`
	// Trips counts the times when the brake went on.
	Trips int `json:"trips,omitempty"`
}

// Failure is one job that got no runner after all retries.
type Failure struct {
	JobID    int64     `json:"job_id"`
	Repo     string    `json:"repo"` // owner/name
	Workflow string    `json:"workflow,omitempty"`
	JobName  string    `json:"job_name,omitempty"`
	JobURL   string    `json:"job_url,omitempty"`
	At       time.Time `json:"at"`
	// Reason is the class of the last launch error: no_capacity, quota,
	// permission, error, or unknown.
	Reason string `json:"reason"`
	// Detail is a short, safe text: for example "3 relaunches".
	Detail string `json:"detail,omitempty"`
	// CheckRun is the result of the GitHub check run: posted,
	// no_permission, no_commit, error or off.
	CheckRun string `json:"check_run,omitempty"`
}

// ReadBrake returns the brake state. A missing key is a brake that is off.
func ReadBrake(ctx context.Context, st provider.StateStore, env string) (Brake, error) {
	var b Brake
	raw, _, err := st.Get(ctx, BrakeKey(env))
	if err != nil || raw == nil {
		return b, err
	}
	err = json.Unmarshal(raw, &b)
	return b, err
}

// UpdateBrake changes the brake state with fn. fn returns false for no
// change.
func UpdateBrake(ctx context.Context, st provider.StateStore, env string, fn func(*Brake) bool) error {
	err := provider.UpdateState(ctx, st, BrakeKey(env), func(old []byte) ([]byte, error) {
		var b Brake
		if old != nil {
			if err := json.Unmarshal(old, &b); err != nil {
				b = Brake{} // a bad value: start again
			}
		}
		if !fn(&b) {
			if old == nil {
				return nil, errNoChange // UpdateState writes a nil value for a missing key
			}
			return old, nil
		}
		return json.Marshal(b)
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

var errNoChange = errors.New("no change")

// ReadFailures returns the recent failures, the newest first.
func ReadFailures(ctx context.Context, st provider.StateStore, env string) ([]Failure, error) {
	raw, _, err := st.Get(ctx, FailuresKey(env))
	if err != nil || raw == nil {
		return nil, err
	}
	var fs []Failure
	err = json.Unmarshal(raw, &fs)
	return fs, err
}

// AddFailure adds a failure. A failure of the same job replaces the old
// one. The state keeps the MaxFailures newest.
func AddFailure(ctx context.Context, st provider.StateStore, env string, f Failure) error {
	return provider.UpdateState(ctx, st, FailuresKey(env), func(old []byte) ([]byte, error) {
		var fs []Failure
		if old != nil {
			if err := json.Unmarshal(old, &fs); err != nil {
				fs = nil // a bad value: start again
			}
		}
		out := []Failure{f}
		for _, o := range fs {
			if o.JobID != f.JobID {
				out = append(out, o)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
		if len(out) > MaxFailures {
			out = out[:MaxFailures]
		}
		return json.Marshal(out)
	})
}

// Since returns the failures at or after t.
func Since(fs []Failure, t time.Time) []Failure {
	var out []Failure
	for _, f := range fs {
		if !f.At.Before(t) {
			out = append(out, f)
		}
	}
	return out
}
