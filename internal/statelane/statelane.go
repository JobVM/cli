// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package statelane gives each controller instance its own state key (a
// lane) in one period (for example a month). The usage meter, the spend
// ledger and the index of the pending records use it (scalability study
// 2026-11, "Several controller instances").
//
// Before, all instances wrote the same shard keys. Each instance waits
// 1 s between two writes of one key (the group commit), but with N
// instances one key got N writes in a second, and GCS answered HTTP 429
// (about one write per second on one object). A lane key has one writer:
// the group commit of that instance keeps it under the limit.
//
// Storage (provider.StateStore):
//
//	<prefix>/<period>/lNN    the key of lane NN (the value is the caller's)
//	<prefix>/<period>/oNN    the owner mark of lane NN: {"t": unix seconds, "k": token}
//
// A reader reads all Lanes lane keys of a period (Keys). A missing key
// has no value. So a reader never misses a lane, and no shared object
// tells which lanes exist. (A first version had one index object for
// each period. All instances wrote it at the start of a burst: with 10
// instances, the joins took more than 5 s, and 226 pending updates were
// lost.)
//
// Join takes a lane for the instance: a lane with no owner mark, or with
// a mark older than OwnerIdle. A create-only write (or a write with the
// version check) of the mark makes the choice exclusive. The owner writes
// its mark again every OwnerRenew while it uses the lane. Join first
// tries a few random lanes. When they are all in use, it reads the owner
// marks of all other lanes (a scan) and takes a free one. Only when no
// lane is free does the instance share a lane with another instance. The
// sum stays right (the version check), but the key can get HTTP 429.
// Also a mark that an idle owner did not renew lets a second instance
// take the lane; when the first owner writes again, they share it.
package statelane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jobvm/cli/provider"
)

// Lanes is the default number of lanes of one period (Lane.Count). A
// reader reads all of them.
const Lanes = 32

// joinLanes is the number of random lanes that one Join tries before
// the scan.
const joinLanes = 8

// scanParallel is the number of parallel reads of the scan.
const scanParallel = 8

// OwnerIdle is the age of an owner mark after which another instance can
// take the lane.
var OwnerIdle = 15 * time.Minute

// OwnerRenew is the age of an owner mark after which the owner writes it
// again (Join of a lane in use).
var OwnerRenew = 5 * time.Minute

// LaneKey returns the key of lane n of a period.
func LaneKey(prefix, period string, n int) string {
	return fmt.Sprintf("%s/%s/l%02d", prefix, period, n)
}

// OwnerKey returns the key of the owner mark of lane n of a period.
func OwnerKey(prefix, period string, n int) string {
	return fmt.Sprintf("%s/%s/o%02d", prefix, period, n)
}

// Keys returns all lane keys of a period with count lanes (0: Lanes). A
// reader reads them; a missing key has no value.
func Keys(prefix, period string, count int) []string {
	if count <= 0 {
		count = Lanes
	}
	out := make([]string, count)
	for i := range out {
		out[i] = LaneKey(prefix, period, i+1)
	}
	return out
}

// owner is the value of an owner mark.
type owner struct {
	T int64 `json:"t"` // the last write (Unix seconds)
	K int64 `json:"k"` // the token of the owner
}

// Lane is the lane of one controller instance for one key prefix.
type Lane struct {
	Store  provider.StateStore
	Prefix string // for example "usage/production"
	// Count is the number of lanes of a period; 0: Lanes. The readers
	// use the same count (Keys).
	Count int
	// Want is the lane that Join tries first (1 to Count). 0: a random
	// lane. Tests set it.
	Want int
	// Now is the clock; nil: time.Now. Tests set it.
	Now func() time.Time

	// tries is the number of random tries (0: joinLanes), and noScan
	// turns off the scan. Only the simulation test sets them, to measure
	// the other options.
	tries  int
	noScan bool

	mu      sync.Mutex
	periods map[string]*join
	token   int64
}

// join is the Join of one period.
type join struct {
	done    chan struct{}
	n       int
	err     error
	marked  time.Time // the last write of the owner mark
	marking bool      // a write of the mark runs now
}

func (l *Lane) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Join takes a lane of period for this instance, once for each period,
// and returns the key of the lane. Concurrent callers share one claim.
// After an error the next call tries again.
func (l *Lane) Join(ctx context.Context, period string) (string, error) {
	for {
		l.mu.Lock()
		if l.periods == nil {
			l.periods = map[string]*join{}
		}
		if l.token == 0 {
			l.token = 1 + rand.Int64N(1<<62)
		}
		j := l.periods[period]
		if j == nil {
			j = &join{done: make(chan struct{})}
			l.periods[period] = j
			l.mu.Unlock()
			// The end of the claim is deferred: a panic in the claim
			// must not keep j in periods with j.done open. A recover
			// up the stack (net/http) then left each later Join of the
			// period waiting for j.done until its context ended.
			var n int
			err := errClaimPanic
			func() {
				defer func() {
					l.mu.Lock()
					j.n, j.err, j.marked = n, err, l.now()
					if err != nil {
						delete(l.periods, period) // the next call tries again
					}
					l.mu.Unlock()
					close(j.done)
				}()
				n, err = l.claim(ctx, period)
			}()
			if err != nil {
				return "", err
			}
			return LaneKey(l.Prefix, period, n), nil
		}
		l.mu.Unlock()
		select {
		case <-j.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if j.err != nil {
			if isCtxErr(j.err) && ctx.Err() == nil {
				// The context of the first caller ended, not the one of
				// this caller: this caller tries the claim itself.
				continue
			}
			// The claim of another caller failed (all its tries). The
			// next call tries again; a store outage must not make each
			// caller wait for its own tries.
			return "", j.err
		}
		l.renew(ctx, period, j)
		return LaneKey(l.Prefix, period, j.n), nil
	}
}

// errClaimPanic is the result of a claim that panicked, for the callers
// that waited for it.
var errClaimPanic = errors.New("statelane: the claim stopped with a panic")

func isCtxErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// renew writes the owner mark of j again when it is older than
// OwnerRenew, in its own goroutine. The caller does not wait.
func (l *Lane) renew(ctx context.Context, period string, j *join) {
	l.mu.Lock()
	now := l.now()
	if j.marking || now.Sub(j.marked) < OwnerRenew {
		l.mu.Unlock()
		return
	}
	j.marking = true
	token := l.token
	l.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		v, _ := json.Marshal(owner{T: now.Unix(), K: token})
		err := safeUpdate(ctx, l.Store, OwnerKey(l.Prefix, period, j.n), func(old []byte) ([]byte, error) {
			var cur owner
			if len(old) > 0 && json.Unmarshal(old, &cur) == nil && cur.K != 0 && cur.K != token && now.Sub(time.Unix(cur.T, 0)) < OwnerIdle {
				return old, nil
			}
			return v, nil
		})
		l.mu.Lock()
		j.marking = false
		if err == nil {
			j.marked = now
		}
		l.mu.Unlock()
	}()
}

// joinTries is the number of tries of a claim after a store error.
const joinTries = 3

// claim takes a lane of period and returns it. It tries again after a
// store error, with a random wait of 0.5 to 1 s.
func (l *Lane) claim(ctx context.Context, period string) (n int, err error) {
	for try := 1; ; try++ {
		n, err = l.claimOnce(ctx, period)
		if err == nil || try >= joinTries {
			return n, err
		}
		t := time.NewTimer(500*time.Millisecond + rand.N(500*time.Millisecond))
		select {
		case <-ctx.Done():
			t.Stop()
			return n, fmt.Errorf("%w (after %w)", ctx.Err(), err)
		case <-t.C:
		}
	}
}

// claimOnce tries joinLanes lanes: Want (or a random lane) first, then
// random lanes. It takes the first lane with no owner mark or with an
// idle mark. When all tried lanes are in use, it reads the marks of all
// other lanes (scan) and tries the free ones. When no lane is free, it
// shares the first one.
//
// The scan costs at most Count-joinLanes reads, in parallel, and only
// when the random tries fail. In a simulation with 128 lanes and 80
// joins (10 instances with 8 index lanes each), 15 % of the runs had a
// lane with two owners with no scan, and 0 % with the scan
// (TestJoinSimulation, 1,000 runs).
func (l *Lane) claimOnce(ctx context.Context, period string) (int, error) {
	count := l.Count
	if count <= 0 {
		count = Lanes
	}
	maxTries := l.tries
	if maxTries <= 0 {
		maxTries = joinLanes
	}
	order := rand.Perm(count)
	first := l.Want
	if first < 1 || first > count {
		first = order[0] + 1
	}
	tries := []int{first}
	rest := make([]int, 0, count)
	for _, i := range order {
		if i+1 == first {
			continue
		}
		if len(tries) < maxTries {
			tries = append(tries, i+1)
		} else {
			rest = append(rest, i+1)
		}
	}
	l.mu.Lock()
	token := l.token
	l.mu.Unlock()
	now := l.now()
	v, _ := json.Marshal(owner{T: now.Unix(), K: token})
	free := func(b []byte) bool {
		if b == nil {
			return true
		}
		var o owner
		return json.Unmarshal(b, &o) != nil || o.K == token || now.Sub(time.Unix(o.T, 0)) >= OwnerIdle
	}
	// take writes the mark of lane n over version ver. It returns false
	// when another instance took the lane first.
	take := func(n int, ver string) (bool, error) {
		err := safePut(ctx, l.Store, OwnerKey(l.Prefix, period, n), v, ver)
		if errors.Is(err, provider.ErrStateConflict) {
			return false, nil
		}
		return err == nil, err
	}
	for _, n := range tries {
		b, ver, err := safeGet(ctx, l.Store, OwnerKey(l.Prefix, period, n))
		if err != nil {
			return 0, err
		}
		if !free(b) {
			continue // another instance uses the lane
		}
		ok, err := take(n, ver)
		if err != nil {
			return 0, err
		}
		if ok {
			return n, nil
		}
	}
	if l.noScan || len(rest) == 0 {
		return first, nil // no free lane: share the first one
	}
	// The scan. A read error skips the lane: the random tries had no
	// store error, and a shared lane is better than no lane. An end of
	// ctx is not a read error of one lane: the claim fails.
	keys := make([]string, len(rest))
	for i, n := range rest {
		keys[i] = OwnerKey(l.Prefix, period, n)
	}
	vers := make([]string, len(rest))
	vals := make([][]byte, len(rest))
	errs := make([]error, len(rest))
	sem := make(chan struct{}, scanParallel)
	var wg sync.WaitGroup
	for i := range keys {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			vals[i], vers[i], errs[i] = safeGet(ctx, l.Store, keys[i])
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		// The context of the caller ended in the scan: all reads failed.
		// A shared lane for the whole period is the wrong answer; the
		// next Join tries again (review 2026-11-28 evening, finding 9).
		return 0, err
	}
	for i, n := range rest {
		if errs[i] != nil || !free(vals[i]) {
			continue
		}
		ok, err := take(n, vers[i])
		if err != nil {
			return 0, err
		}
		if ok {
			return n, nil
		}
	}
	return first, nil // no free lane: share the first one
}

func safeGet(ctx context.Context, st provider.StateStore, key string) (b []byte, ver string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("statelane: state store panic: %v", r)
		}
	}()
	return st.Get(ctx, key)
}

func safePut(ctx context.Context, st provider.StateStore, key string, v []byte, ver string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("statelane: state store panic: %v", r)
		}
	}()
	return st.Put(ctx, key, v, ver)
}

func safeUpdate(ctx context.Context, st provider.StateStore, key string, fn func([]byte) ([]byte, error)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("statelane: state store panic: %v", r)
		}
	}()
	return provider.UpdateState(ctx, st, key, fn)
}

// Gaps remembers the last write of each key in one process. A group
// commit on a store with item keys (GCS, provider.ItemState) waits with
// it before a write; other stores have no write limit on one key. Before, a writer that started
// after an empty queue wrote at once, also when the last write of the key
// was less than 1 s before: with one instance, the 2,000-job burst got
// 1.10 answers HTTP 429 for each job on the pending shards (scalability
// study 2026-11). The zero value is ready.
type Gaps struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// Wait waits until gap after the last write of key, or until ctx ends.
func (g *Gaps) Wait(ctx context.Context, key string, gap time.Duration) {
	g.mu.Lock()
	at := g.last[key]
	g.mu.Unlock()
	d := time.Until(at.Add(gap))
	if at.IsZero() || d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Wrote records a write of key now. It drops old entries, so the map
// stays small.
func (g *Gaps) Wrote(key string, gap time.Duration) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if len(g.last) >= 1024 {
		for k, at := range g.last {
			if now.Sub(at) > gap {
				delete(g.last, k)
			}
		}
	}
	g.last[key] = now
}
