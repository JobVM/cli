// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package projectrecords reads the records of the customer project that
// a hosted runner product cannot read (D10 of
// a study, docs/project-records.md):
//
//   - Once an hour: the free Cloud Monitoring metrics of the NAT gateways
//     and of the VMs of the install (NAT packet drops for lack of ports,
//     the NAT port use, the disk peaks against the provisioned limits).
//   - Once a day: the role recommendations of the IAM recommender for the
//     runner service accounts.
//
// The Tracker keeps one snapshot in the state store. A claim in the state
// store makes sure that the controller instances read the cloud once for
// each interval in all. The Emit hook gets each read: the controller
// writes the events project.nat, job.project_records and project.iam.
package projectrecords

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
)

// StateKey is the state key of the snapshot (one for each install).
const StateKey = "project-records"

// DefaultInterval is the time between two metric reads.
const DefaultInterval = time.Hour

// IAMInterval is the time between two reads of the role recommendations.
// Google refreshes them about once a day.
const IAMInterval = 24 * time.Hour

// IAMRetryAfter is the time to the next recommendation read after a read
// that failed (no permission, the API is off).
const IAMRetryAfter = 6 * time.Hour

// ClaimTTL: an instance that claimed a read and did not finish it in this
// time lost it (a stop), and another instance can read.
const ClaimTTL = 10 * time.Minute

// Delay is the age of the end of a read window. Google makes a sample
// visible up to 240 s after its end (the ingestDelay of the metric
// descriptors, measured 2026-11-26); 10 minutes gives a margin.
const Delay = 10 * time.Minute

// MaxWindow is the longest window of one read. After a long stop, the
// older records are not read.
const MaxWindow = 6 * time.Hour

// The status of a read.
const (
	StatusOK     = "ok"
	StatusDenied = "denied" // no permission, or the API is off
	StatusError  = "error"
	// StatusIncomplete: the cloud has more records than one read gets.
	// The read has the known part.
	StatusIncomplete = "incomplete"
)

// Snapshot is the value of StateKey.
type Snapshot struct {
	// The metric part: the time of the last read, the end of its window
	// (the next window starts there), the status and the counts.
	Updated   time.Time `json:"updated,omitzero"`
	WindowEnd time.Time `json:"window_end,omitzero"`
	Status    string    `json:"status,omitempty"`
	Error     string    `json:"error,omitempty"` // the first error (no secret)
	Calls     int       `json:"calls,omitempty"`
	Series    int       `json:"series,omitempty"`
	VMs       int       `json:"vms,omitempty"`
	Gateways  int       `json:"gateways,omitempty"`
	// SeriesDay is the count of the series of the reads of the last 24
	// hours (the cloud bills the read API by the returned series).
	SeriesDay int       `json:"series_day,omitempty"`
	DayStart  time.Time `json:"day_start,omitzero"`
	// The recommendation part.
	IAMUpdated time.Time `json:"iam_updated,omitzero"`
	IAMStatus  string    `json:"iam_status,omitempty"`
	IAMError   string    `json:"iam_error,omitempty"`
	IAMRecs    int       `json:"iam_recs,omitempty"`
	IAMMembers int       `json:"iam_members,omitempty"`
	// Claimed: an instance started a read at this time.
	Claimed time.Time `json:"claimed,omitzero"`
}

// Read is one read of this instance, for the Emit hook.
type Read struct {
	// Metrics is true when the read has the metric part.
	Metrics    bool
	Start, End time.Time
	Status     string
	Error      string
	Result     provider.RecordsResult
	// IAM is true when the read has the recommendation part.
	IAM       bool
	IAMStatus string
	IAMError  string
	Members   []string
	Recs      []provider.RoleRecommendation
}

// Tracker reads the records. A nil *Tracker does nothing.
type Tracker struct {
	Source provider.ProjectRecorder
	Store  provider.StateStore // nil: each instance reads for itself
	// Prefix is the start of the VM names of the install; Gateways are
	// the NAT gateway names of the install.
	Prefix   string
	Gateways []string
	// Members returns the runner service accounts
	// ("serviceAccount:EMAIL"). Nil or empty: no recommendation read.
	Members func() []string
	// Interval is the time between two metric reads; 0: DefaultInterval.
	Interval time.Duration
	// Emit gets each read of this instance. Nil: none.
	Emit func(ctx context.Context, r Read)
	Log  *slog.Logger
	Now  func() time.Time

	mu   sync.Mutex
	snap Snapshot
}

func (t *Tracker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tracker) interval() time.Duration {
	if t.Interval > 0 {
		return t.Interval
	}
	return DefaultInterval
}

func (t *Tracker) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

func (t *Tracker) members() []string {
	if t.Members == nil {
		return nil
	}
	return t.Members()
}

// Snapshot returns the snapshot of this instance.
func (t *Tracker) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snap
}

// due tells which parts of a snapshot need a read now.
func (t *Tracker) due(s Snapshot, now time.Time) (metrics, iam bool) {
	metrics = s.Updated.IsZero() || now.Sub(s.Updated) >= t.interval()
	iamWait := IAMInterval
	if s.IAMStatus == StatusDenied || s.IAMStatus == StatusError {
		iamWait = IAMRetryAfter
	}
	iam = len(t.members()) > 0 && (s.IAMUpdated.IsZero() || now.Sub(s.IAMUpdated) >= iamWait)
	return metrics, iam
}

// Tick reads the records that are due and that no other instance reads
// now. The janitor calls it. An error is returned when a part failed.
func (t *Tracker) Tick(ctx context.Context) error {
	if t == nil || t.Source == nil || t.Prefix == "" {
		return nil
	}
	now := t.now()
	if m, i := t.due(t.Snapshot(), now); !m && !i {
		return nil // fresh in memory: no state read (the janitor ticks often)
	}
	if t.Store == nil {
		cur := t.Snapshot()
		m, i := t.due(cur, now)
		return t.read(ctx, now, cur, m, i)
	}
	var stored Snapshot
	var m, i, claimed bool
	err := provider.UpdateState(ctx, t.Store, StateKey, func(old []byte) ([]byte, error) {
		stored, claimed = Snapshot{}, false
		if len(old) > 0 {
			_ = json.Unmarshal(old, &stored) // a bad value is read again
		}
		m, i = t.due(stored, now)
		if !m && !i {
			return old, nil
		}
		if !stored.Claimed.IsZero() && now.Sub(stored.Claimed) < ClaimTTL {
			return old, nil
		}
		s := stored
		s.Claimed = now
		claimed = true
		return json.Marshal(s)
	})
	if err != nil {
		return err
	}
	if !claimed {
		t.mu.Lock()
		if stored.Updated.After(t.snap.Updated) || stored.IAMUpdated.After(t.snap.IAMUpdated) {
			t.snap = stored
		}
		t.mu.Unlock()
		return nil
	}
	return t.read(ctx, now, stored, m, i)
}

// read makes the due parts of a read, keeps the snapshot and emits it.
func (t *Tracker) read(ctx context.Context, now time.Time, prev Snapshot, metrics, iam bool) error {
	snap := prev
	snap.Claimed = time.Time{}
	rd := Read{}
	var errs []error
	if metrics {
		end := now.Add(-Delay).Truncate(time.Minute)
		start := prev.WindowEnd
		if start.IsZero() {
			start = end.Add(-t.interval())
		}
		if end.Sub(start) > MaxWindow {
			start = end.Add(-MaxWindow)
		}
		rd.Metrics, rd.Start, rd.End = true, start, end
		if end.Sub(start) < time.Minute {
			rd.Metrics = false // nothing new to read
			snap.Updated = now
		} else {
			res, err := t.Source.ProjectRecords(ctx, provider.RecordsQuery{Start: start, End: end, Prefix: t.Prefix, Gateways: t.Gateways})
			rd.Result = res
			snap.Updated, snap.Calls, snap.Series = now, res.Calls, res.Series
			if snap.DayStart.IsZero() || now.Sub(snap.DayStart) >= 24*time.Hour {
				snap.DayStart, snap.SeriesDay = now, 0
			}
			snap.SeriesDay += res.Series
			switch {
			case err == nil:
				rd.Status, snap.Status, snap.Error = StatusOK, StatusOK, ""
				snap.WindowEnd, snap.VMs, snap.Gateways = end, len(res.VMs), len(res.Gateways)
			case errors.Is(err, pages.ErrIncomplete):
				// The known part is in use, and the window moves on: a new
				// read of the same window stops at the same place, and
				// the cloud bills it.
				rd.Status, rd.Error = StatusIncomplete, textcut.Bytes(err.Error(), 300)
				snap.Status, snap.Error = rd.Status, rd.Error
				snap.WindowEnd, snap.VMs, snap.Gateways = end, len(res.VMs), len(res.Gateways)
				errs = append(errs, err)
			default:
				rd.Status = StatusError
				if errors.Is(err, provider.ErrRecordsDenied) {
					rd.Status = StatusDenied
				}
				// The window stays: the next read covers it (up to MaxWindow).
				if snap.WindowEnd.IsZero() {
					snap.WindowEnd = start
				}
				snap.Status, snap.Error = rd.Status, textcut.Bytes(err.Error(), 300)
				rd.Error = snap.Error
				errs = append(errs, err)
			}
		}
	}
	if iam {
		members := t.members()
		recs, err := t.Source.RoleRecommendations(ctx, members)
		rd.IAM, rd.Members, rd.Recs = true, members, recs
		snap.IAMUpdated, snap.IAMMembers, snap.IAMRecs = now, len(members), len(recs)
		switch {
		case err == nil:
			rd.IAMStatus, snap.IAMStatus, snap.IAMError = StatusOK, StatusOK, ""
		case errors.Is(err, pages.ErrIncomplete):
			// The next read is after IAMInterval: an early one stops at
			// the same place.
			rd.IAMStatus, rd.IAMError = StatusIncomplete, textcut.Bytes(err.Error(), 300)
			snap.IAMStatus, snap.IAMError = rd.IAMStatus, rd.IAMError
			errs = append(errs, err)
		default:
			rd.IAMStatus = StatusError
			if errors.Is(err, provider.ErrRecordsDenied) {
				rd.IAMStatus = StatusDenied
			}
			snap.IAMStatus, snap.IAMError = rd.IAMStatus, textcut.Bytes(err.Error(), 300)
			rd.IAMError = snap.IAMError
			errs = append(errs, err)
		}
	}
	t.mu.Lock()
	t.snap = snap
	t.mu.Unlock()
	if t.Store != nil {
		raw, err := json.Marshal(snap)
		if err == nil {
			err = provider.UpdateState(ctx, t.Store, StateKey, func(old []byte) ([]byte, error) {
				if len(old) > 0 {
					var cur Snapshot
					if json.Unmarshal(old, &cur) == nil && !cur.Claimed.Equal(now) {
						// Another instance took over the claim and may have written newer data.
						return old, nil
					}
				}
				return raw, nil
			})
		}
		if err != nil {
			t.log().Warn("project records: write the shared state", "err", err)
		}
	}
	lvl := slog.LevelInfo
	if len(errs) > 0 {
		lvl = slog.LevelWarn
	}
	t.log().Log(ctx, lvl, "project records read", "metrics", rd.Metrics, "status", rd.Status, "calls", rd.Result.Calls,
		"series", rd.Result.Series, "vms", len(rd.Result.VMs), "gateways", len(rd.Result.Gateways),
		"iam", rd.IAM, "iam_status", rd.IAMStatus, "recommendations", len(rd.Recs), "err", rd.Error, "iam_err", rd.IAMError)
	if t.Emit != nil && (rd.Metrics || rd.IAM) {
		t.Emit(ctx, rd)
	}
	return errors.Join(errs...)
}
