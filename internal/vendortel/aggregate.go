// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

// DaySlots is the number of day keys in the state store. The key of a day
// is its number since 1970 modulo DaySlots. A slot with an older day
// starts again from zero, so the store keeps at most DaySlots days.
const DaySlots = 8

// The launch time histogram: bucket i holds the times up to
// bucketBase * bucketFactor^i. The quantile is the upper bound of its
// bucket, so it is at most 10 % high.
const (
	bucketBase   = 100.0 // ms
	bucketFactor = 1.1
	bucketMax    = 130 // 100 ms * 1.1^130 is about 6.8 hours
)

// Day is the summary of one UTC day in the state store. It has counts
// only: event names and reasons from the fixed catalog, machine families
// and launch time buckets.
type Day struct {
	Day      string                      `json:"day"` // YYYY-MM-DD (UTC)
	Events   map[string]map[string]int64 `json:"events,omitempty"`
	Launch   map[int]int64               `json:"launch,omitempty"` // histogram bucket: count
	Families map[string]Family           `json:"families,omitempty"`

	// Schema v1.2.
	// Phases is one histogram for each phase of the start timeline
	// (job.timeline): phase: bucket: count. Bucket -1 is 0 ms.
	Phases map[string]map[int]int64 `json:"phases,omitempty"`
	// Cache has the cache totals per cache type (CacheTypes).
	Cache map[string]CacheTotals `json:"cache,omitempty"`
	// Doctor has the results of the daily doctor run: check ID: status:
	// count.
	Doctor map[string]map[string]int64 `json:"doctor,omitempty"`
	// Crashes are the recovered panic stacks (opt-in only).
	Crashes []Crash `json:"crashes,omitempty"`

	// Schema v1.3 (v13.go).
	// Sizes has the VM launches per machine family and size key.
	Sizes map[string]map[string]Family `json:"sizes,omitempty"`
	// Capacity has the capacity outcomes: region: family: modes.
	Capacity map[string]map[string]CapacityModes `json:"capacity,omitempty"`
}

// DayOf returns the UTC day of t as YYYY-MM-DD.
func DayOf(t time.Time) string { return t.UTC().Format(time.DateOnly) }

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// Prefix returns the state key prefix of an environment.
func Prefix(env string) string {
	if env == "" {
		env = "production"
	}
	return "vendortel/" + keyUnsafe.ReplaceAllString(strings.ToLower(env), "-")
}

// DayKey returns the state key of the slot of a day (YYYY-MM-DD).
func DayKey(env, day string) string {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return Prefix(env) + "/day/x"
	}
	days := t.Unix() / 86400
	return fmt.Sprintf("%s/day/%d", Prefix(env), ((days%DaySlots)+DaySlots)%DaySlots)
}

func bucket(d time.Duration) int {
	ms := float64(d.Milliseconds())
	if ms <= bucketBase {
		return 0
	}
	i := int(math.Ceil(math.Log(ms/bucketBase) / math.Log(bucketFactor)))
	return min(i, bucketMax)
}

func bucketUpper(i int) int64 {
	if i < 0 {
		return 0
	}
	return int64(math.Round(bucketBase * math.Pow(bucketFactor, float64(i))))
}

func msDuration(ms int64) time.Duration { return time.Duration(ms) * time.Millisecond }

// Quantile returns the q quantile (0 to 1) of the launch times in ms, or
// 0 when the day has no launch.
func (d Day) Quantile(q float64) int64 { return quantile(d.Launch, q) }

func histCount(h map[int]int64) int64 {
	var n int64
	for _, c := range h {
		if c > 0 {
			n += c
		}
	}
	return n
}

// quantile returns the q quantile (0 to 1) of a histogram in ms: the
// upper bound of the bucket of the rank. 0 when the histogram is empty.
func quantile(h map[int]int64, q float64) int64 {
	n := histCount(h)
	if n == 0 {
		return 0
	}
	idx := make([]int, 0, len(h))
	for i, c := range h {
		if c > 0 {
			idx = append(idx, i)
		}
	}
	sort.Ints(idx)
	rank := int64(math.Ceil(q * float64(n)))
	rank = max(rank, 1)
	var acc int64
	for _, i := range idx {
		acc += h[i]
		if acc >= rank {
			return bucketUpper(i)
		}
	}
	return bucketUpper(idx[len(idx)-1])
}

// add adds the counts of o to d.
func (d *Day) add(o *Day) {
	for e, rs := range o.Events {
		if d.Events == nil {
			d.Events = map[string]map[string]int64{}
		}
		if d.Events[e] == nil {
			d.Events[e] = map[string]int64{}
		}
		for r, n := range rs {
			d.Events[e][r] += n
		}
	}
	for i, n := range o.Launch {
		if d.Launch == nil {
			d.Launch = map[int]int64{}
		}
		d.Launch[i] += n
	}
	for f, c := range o.Families {
		if d.Families == nil {
			d.Families = map[string]Family{}
		}
		cur := d.Families[f]
		cur.Spot += c.Spot
		cur.OnDemand += c.OnDemand
		d.Families[f] = cur
	}
	for ph, h := range o.Phases {
		if d.Phases == nil {
			d.Phases = map[string]map[int]int64{}
		}
		if d.Phases[ph] == nil {
			d.Phases[ph] = map[int]int64{}
		}
		for i, n := range h {
			d.Phases[ph][i] += n
		}
	}
	for t, c := range o.Cache {
		if d.Cache == nil {
			d.Cache = map[string]CacheTotals{}
		}
		cur := d.Cache[t]
		cur.add(c)
		d.Cache[t] = cur
	}
	for id, st := range o.Doctor {
		if d.Doctor == nil {
			d.Doctor = map[string]map[string]int64{}
		}
		if d.Doctor[id] == nil {
			d.Doctor[id] = map[string]int64{}
		}
		for s, n := range st {
			d.Doctor[id][s] += n
		}
	}
	for _, c := range o.Crashes {
		d.Crashes = mergeCrash(d.Crashes, c)
	}
	d.addV13(o)
}

func (d *Day) empty() bool {
	return len(d.Events) == 0 && len(d.Launch) == 0 && len(d.Families) == 0 &&
		len(d.Phases) == 0 && len(d.Cache) == 0 && len(d.Doctor) == 0 && len(d.Crashes) == 0 &&
		len(d.Sizes) == 0 && len(d.Capacity) == 0
}

// Aggregator counts the decision events in memory. Observe is the hook of
// events.Emitter: it takes a lock and adds to a few maps, nothing more.
// Flush (the janitor) adds the counts to the state store.
type Aggregator struct {
	Now func() time.Time

	mu      sync.Mutex
	pending map[string]*Day
}

func (a *Aggregator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// launchRuntimes are the launch.done reasons that count in families.
var launchRuntimes = []events.Reason{events.RuntimeVM, events.RuntimePool}

// Observe adds one event. It reads only the event name, the reason, the
// duration of launch.done, and the machine family and the spot flag of a
// VM launch. For the capacity outcomes (schema v1.3, observeV13) it also
// reads the machine type, the spot flag, the region of the zone and the
// flag details.first_spot of launch.fallback. It never keeps a name, an
// ID, a zone or another detail of the event.
func (a *Aggregator) Observe(ev events.Event) {
	if a == nil || !events.Known(string(ev.Name)) {
		return
	}
	if !events.Valid(ev.Name, ev.Reason) {
		ev.Reason = events.Other // as Emit does
	}
	defer func() { _ = recover() }()
	day := DayOf(a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.dayLocked(day)
	one := &Day{Events: map[string]map[string]int64{string(ev.Name): {string(ev.Reason): 1}}}
	switch ev.Name {
	case events.JobTimeline:
		// Schema v1.2: the phase times only (no job, no name).
		for ph, ms := range phasesOf(ev.Details) {
			if one.Phases == nil {
				one.Phases = map[string]map[int]int64{}
			}
			one.Phases[ph] = map[int]int64{phaseBucket(ms): 1}
		}
	case events.StickyOp:
		if lookup, hit := stickyCache(string(ev.Reason)); lookup {
			c := CacheTotals{Lookups: 1}
			if hit {
				c.Hits = 1
			}
			one.Cache = map[string]CacheTotals{"sticky": c}
		}
	}
	if ev.Name == events.LaunchDone {
		if ev.Duration > 0 {
			one.Launch = map[int]int64{bucket(ev.Duration): 1}
		}
		if f := FamilyOf(ev.MachineType); f != "" && slices.Contains(launchRuntimes, ev.Reason) {
			c := Family{}
			if ev.Spot == "true" {
				c.Spot = 1
			} else {
				c.OnDemand = 1
			}
			one.Families = map[string]Family{f: c}
		}
	}
	observeV13(one, ev) // schema v1.3: the size cell and the capacity outcome
	d.add(one)
}

// dayLocked returns the pending day; a.mu is held.
func (a *Aggregator) dayLocked(day string) *Day {
	if a.pending == nil {
		a.pending = map[string]*Day{}
	}
	d := a.pending[day]
	if d == nil {
		d = &Day{Day: day}
		a.pending[day] = d
	}
	return d
}

// CacheUse adds cache counts of one cache type (CacheTypes) to the
// current day: lookups, hits (at most lookups), the bytes that a VM
// restores and the bytes that a VM saves. The keyless cache endpoint
// (internal/cachesign) calls it. It only adds to counters in memory.
func (a *Aggregator) CacheUse(kind string, lookups, hits, restored, saved int64) {
	if a == nil || !slices.Contains(CacheTypes, kind) {
		return
	}
	c := CacheTotals{Lookups: max(lookups, 0), Hits: max(min(hits, lookups), 0), BytesRestored: max(restored, 0), BytesSaved: max(saved, 0)}
	day := DayOf(a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dayLocked(day).add(&Day{Cache: map[string]CacheTotals{kind: c}})
}

// DoctorResults adds the results of one doctor run (check ID: status) to
// the current day. Only IDs that the server accepts and the statuses
// pass, warn, fail and skip count.
func (a *Aggregator) DoctorResults(results map[string]string) {
	if a == nil {
		return
	}
	one := &Day{Doctor: map[string]map[string]int64{}}
	for id, st := range results {
		st = strings.ToLower(st)
		if checkIDRE.MatchString(id) && slices.Contains(DoctorStatuses, st) {
			one.Doctor[id] = map[string]int64{st: 1}
		}
	}
	if len(one.Doctor) == 0 {
		return
	}
	day := DayOf(a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dayLocked(day).add(one)
}

// take returns the pending days and clears them.
func (a *Aggregator) take() map[string]*Day {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.pending
	a.pending = nil
	return p
}

// putBack returns days that Flush could not write.
func (a *Aggregator) putBack(days map[string]*Day) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		a.pending = map[string]*Day{}
	}
	for k, d := range days {
		if cur := a.pending[k]; cur != nil {
			cur.add(d)
		} else {
			a.pending[k] = d
		}
	}
}

// DecodeDay reads a stored day. A value of another day gives an empty
// day (the slot starts again).
func DecodeDay(b []byte, day string) Day {
	var d Day
	if len(b) > 0 {
		_ = json.Unmarshal(b, &d) // a bad value starts again from zero
	}
	if d.Day != day {
		return Day{Day: day}
	}
	return d
}

// Flush adds the counts in memory to the day keys of the state store.
// On an error the counts stay in memory for the next Flush.
func (a *Aggregator) Flush(ctx context.Context, st provider.StateStore, env string) error {
	if a == nil || st == nil {
		return nil
	}
	days := a.take()
	failed := map[string]*Day{}
	var firstErr error
	for day, d := range days {
		if d.empty() {
			continue
		}
		err := provider.UpdateState(ctx, st, DayKey(env, day), func(old []byte) ([]byte, error) {
			cur := DecodeDay(old, day)
			cur.add(d)
			return json.Marshal(cur)
		})
		if err != nil {
			failed[day] = d
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(failed) > 0 {
		a.putBack(failed)
	}
	return firstErr
}

// ReadDay reads the stored summary of one day.
func ReadDay(ctx context.Context, st provider.StateStore, env, day string) (Day, error) {
	b, _, err := st.Get(ctx, DayKey(env, day))
	if err != nil {
		return Day{}, err
	}
	return DecodeDay(b, day), nil
}
