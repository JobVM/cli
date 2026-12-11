// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The rate-limit reserve (docs/github-apps.md, "Rate-limit reserve").
// The controller keeps a part of the core rate limit of each App
// installation for the critical calls: the JIT config, the job status,
// the runner delete and the re-run. A call that the caller marks as low
// priority (WithLowPriority: the scan of queued jobs, the canary, the
// lookups for telemetry) does not go out when all known installations of
// the owner are below the reserve. It gets a rate-limit error with the
// reset time, as a real rate limit, so the caller stops and the next run
// tries again. Idea: GARM workers/scaleset (ReserveUsagePercentage).

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultReservePercent is the share of the core limit that the reserve
// keeps for critical calls (JOBVM_GITHUB_RESERVE_PCT).
const DefaultReservePercent = 10

// DefaultOptionalPercent is the share of the core limit below which the
// controller skips its optional GitHub steps (the budget guard,
// JOBVM_GITHUB_OPTIONAL_PCT; see OptionalLow and
// docs/design/swap-and-free-list.md, "The GitHub budget guard").
const DefaultOptionalPercent = 20

type lowKey struct{}

// WithLowPriority marks the GitHub calls of ctx as low priority: the
// reserve can hold them back.
func WithLowPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, lowKey{}, true)
}

// IsLowPriority tells if ctx has the low-priority mark.
func IsLowPriority(ctx context.Context) bool {
	v, _ := ctx.Value(lowKey{}).(bool)
	return v
}

// IsReserved tells if err is the answer of the reserve: a low-priority
// call that did not go out.
func IsReserved(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Reserved
}

// Reserve tracks the read sequence of the core rate-limit bucket of each
// credential and installation from the response headers (Sequences). The
// zero value with Percent 0 holds nothing back.
type Reserve struct {
	// Percent of the limit kept for critical calls (0 to 50). 0: off.
	Percent int
	// OptionalPercent is the floor of the budget guard (0 to 80): when
	// all known tokens (credential and installation) of an owner have
	// less than this share of their limit left, OptionalLow is true. The callers then skip their
	// optional steps (the swap checks, the free list). 0: the guard is
	// off. It is not less than Percent in the configuration.
	OptionalPercent int
	Now             func() time.Time // time.Now when nil
	// OnDefer is called for each low-priority call that the reserve held
	// back (the metric jobvm_github_reserve_deferrals_total).
	OnDefer func(method, path string)
	// Usable reports whether a previously observed token (cred, inst) is
	// still usable for owner (for example Pool.TokenUsable). When nil,
	// every observed token counts.
	Usable func(cred, owner string, inst int64) bool

	mu     sync.Mutex
	owners map[string]map[bucketOwner]*Sequences // lower-case owner -> token -> core sequences
}

// bucketOwner is the token that a rate-limit bucket belongs to: the pool
// credential (its name, "" with no pool) and the installation (0 for a
// static token). Two tokens of one owner never share a key, also two
// static tokens with the installation 0.
type bucketOwner struct {
	cred string
	inst int64
}

// ReserveState is the state of one owner, for the console and the logs.
type ReserveState struct {
	Owner     string    `json:"owner"`
	Remaining int64     `json:"remaining"` // the highest remaining value of the installations
	Limit     int64     `json:"limit"`
	Reserve   int64     `json:"reserve"`
	Low       bool      `json:"low"`
	Reset     time.Time `json:"reset"`
}

func (r *Reserve) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reserve) on() bool { return r != nil && r.Percent > 0 }

// guardOn tells if the budget guard is on.
func (r *Reserve) guardOn() bool { return r != nil && r.OptionalPercent > 0 }

// observe records the answer to a call with method and path of the token
// (cred, inst). Only the read sequence of the core resource counts
// (Sequences): the answers of the JIT config and of the runner deletes,
// and the GETs that GitHub counts with them, must not move the reserve
// or the budget guard.
func (r *Reserve) observe(cred, owner string, inst int64, method, path string, h http.Header) {
	if (!r.on() && !r.guardOn()) || owner == "" {
		return
	}
	b, ok := parseBucket(method, path, h, r.now())
	if !ok || b.Resource != "core" || b.Limit <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.owners == nil {
		r.owners = map[string]map[bucketOwner]*Sequences{}
	}
	k := strings.ToLower(owner)
	if r.owners[k] == nil {
		r.owners[k] = map[bucketOwner]*Sequences{}
	}
	key := bucketOwner{cred, inst}
	if r.owners[k][key] == nil {
		r.owners[k][key] = &Sequences{}
	}
	r.owners[k][key].Add(method, b)
}

type tokenBucket struct {
	key bucketOwner
	b   Bucket
}

// usableReadBuckets returns a snapshot of the read sequence of each
// usable token of owner. It calls r.Usable outside r.mu.
func (r *Reserve) usableReadBuckets(owner string) []Bucket {
	r.mu.Lock()
	var snap []tokenBucket
	for key, s := range r.owners[strings.ToLower(owner)] {
		if b, ok := s.Read(); ok {
			snap = append(snap, tokenBucket{key: key, b: b})
		}
	}
	usable := r.Usable
	r.mu.Unlock()
	out := make([]Bucket, 0, len(snap))
	for _, e := range snap {
		if usable != nil && !usable(e.key.cred, owner, e.key.inst) {
			continue
		}
		out = append(out, e.b)
	}
	return out
}

// reserveOf is the number of calls that the reserve keeps for a limit.
func (r *Reserve) reserveOf(limit int64) int64 {
	return shareOf(limit, min(r.Percent, 50))
}

// floorOf is the floor of the budget guard for a limit.
func (r *Reserve) floorOf(limit int64) int64 {
	return shareOf(limit, min(r.OptionalPercent, 80))
}

func shareOf(limit int64, pct int) int64 { return limit * int64(max(pct, 0)) / 100 }

// low tells if all known tokens (credential and installation) of the
// owner are below the reserve, and the soonest reset time of them. A bucket after its reset
// time counts as full. No known bucket: not low.
func (r *Reserve) low(owner string) (bool, time.Time) {
	if !r.on() {
		return false, time.Time{}
	}
	return r.below(owner, r.reserveOf)
}

// below tells if all known usable tokens of the owner have fewer
// calls left than floor(limit), and the soonest reset time of them.
func (r *Reserve) below(owner string, floor func(int64) int64) (bool, time.Time) {
	if owner == "" {
		return false, time.Time{}
	}
	now := r.now()
	return belowBuckets(r.usableReadBuckets(owner), floor, now)
}

func belowBuckets(bs []Bucket, floor func(int64) int64, now time.Time) (bool, time.Time) {
	if len(bs) == 0 {
		return false, time.Time{}
	}
	var soonest time.Time
	for _, b := range bs {
		if !b.Reset.After(now) || b.Remaining >= floor(b.Limit) {
			return false, time.Time{}
		}
		if soonest.IsZero() || b.Reset.Before(soonest) {
			soonest = b.Reset
		}
	}
	return true, soonest
}

// Budget is the budget of one owner for the guard of the optional
// steps. It holds no secret: an owner name and numbers.
type Budget struct {
	Owner     string    `json:"owner"`
	Remaining int64     `json:"remaining"` // the highest remaining value of the installations
	Limit     int64     `json:"limit"`
	Floor     int64     `json:"floor"` // the guard acts below this
	Reset     time.Time `json:"reset"` // the soonest reset of the installations
}

// OptionalLow is the budget guard. It tells if the optional GitHub steps
// for owner must wait: all known tokens (credential and installation) of
// the owner have fewer calls left in the read sequence of core than
// OptionalPercent of their limit, before their reset.
// No known bucket, a bucket after its reset, or the guard off: false.
// The rule is the rule of the reserve (low) with a higher floor, so the
// optional steps stop first, the low-priority calls next, and the
// critical calls keep the last part of the limit. b tells the bucket
// with the most calls left (for the log line and the event).
func (r *Reserve) OptionalLow(owner string) (b Budget, low bool) {
	if !r.guardOn() || owner == "" {
		return b, false
	}
	now := r.now()
	// One snapshot for the decision and the numbers: before, an answer
	// between two locks could give an event with more calls left than
	// the floor.
	bs := r.usableReadBuckets(owner)
	low, reset := belowBuckets(bs, r.floorOf, now)
	if !low {
		return b, false
	}
	b = Budget{Owner: strings.ToLower(owner), Remaining: -1, Reset: reset}
	for _, x := range bs {
		if x.Remaining > b.Remaining {
			b.Remaining, b.Limit, b.Floor = x.Remaining, x.Limit, r.floorOf(x.Limit)
		}
	}
	return b, true
}

// State returns the state of each known owner, sorted by owner.
func (r *Reserve) State() []ReserveState {
	if !r.on() {
		return nil
	}
	now := r.now()
	type ownerSnap struct {
		owner   string
		buckets []tokenBucket
	}
	r.mu.Lock()
	snaps := make([]ownerSnap, 0, len(r.owners))
	for o, tokens := range r.owners {
		var tb []tokenBucket
		for key, s := range tokens {
			if b, ok := s.Read(); ok {
				tb = append(tb, tokenBucket{key: key, b: b})
			}
		}
		if len(tb) > 0 {
			snaps = append(snaps, ownerSnap{owner: o, buckets: tb})
		}
	}
	usable := r.Usable
	r.mu.Unlock()
	var out []ReserveState
	for _, sn := range snaps {
		bs := make([]Bucket, 0, len(sn.buckets))
		for _, e := range sn.buckets {
			if usable != nil && !usable(e.key.cred, sn.owner, e.key.inst) {
				continue
			}
			bs = append(bs, e.b)
		}
		if len(bs) == 0 {
			continue
		}
		st := ReserveState{Owner: sn.owner, Remaining: -1}
		for _, b := range bs {
			rem, limit := b.Remaining, b.Limit
			if !b.Reset.After(now) {
				rem = limit
			}
			if rem > st.Remaining {
				st.Remaining, st.Limit, st.Reserve, st.Reset = rem, limit, r.reserveOf(limit), b.Reset
			}
		}
		st.Low, _ = belowBuckets(bs, r.reserveOf, now)
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Owner < out[j].Owner })
	return out
}

// hold returns the error for a low-priority call that the reserve holds
// back, or nil.
func (r *Reserve) hold(ctx context.Context, method, path string) error {
	if !r.on() || !IsLowPriority(ctx) {
		return nil
	}
	low, until := r.low(ownerOf(path))
	if !low {
		return nil
	}
	if r.OnDefer != nil {
		p, _, _ := strings.Cut(path, "?")
		r.OnDefer(method, p)
	}
	return &APIError{Status: http.StatusTooManyRequests, RateLimited: true, Reserved: true, RetryAt: until,
		Message: method + " " + path + ": the GitHub rate limit of the owner is in the reserve for critical calls until " +
			until.UTC().Format(time.RFC3339) + "; a low-priority call waits"}
}
