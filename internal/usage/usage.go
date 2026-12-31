// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package usage counts the jobs of an install per UTC month (job usage
// metering). See docs/usage-metering.md.
//
// One job is one GitHub job that started on a runner of the install (the
// workflow_job in_progress webhook): a VM, a warm pool VM, a serverless
// task, a worker pool slot or a scale set runner. A re-run of a workflow
// gives new job IDs, so it counts again. A job that never started on a
// runner of the install does not count. A fail runner (fail fast) does
// not count. A second webhook of the same job does not count again in
// the same month.
//
// The count is a soft meter. The controller counts after the job
// started. A count error, a slow store or a count over the limit never
// blocks, delays or refuses a job.
//
// Storage (provider.StateStore, shared by all controller instances):
//
//	usage/<env>/<yyyy-mm>/<nn>   one shard of the month: the count, the count per kind, the recent job keys
//	usage/<env>/<yyyy-mm>/lNN    the key of one controller instance (internal/statelane): the same fields as a shard
//	usage/<env>/<yyyy-mm>/oNN    the owner mark of lane NN
//	usage/<env>/<yyyy-mm>/warned the limit warnings that were logged in the month
//	claims/usage/<env>/<yyyy-mm>/<job key> the claim of one job (a store with item keys)
//
// A store with item keys (provider.ItemState: GCS) counts a job in two
// steps (countitem.go): a create-only write of the job key claims the
// job (exactly one claim, also across instances), and then the instance
// adds the job to its own lane key. Other stores (one process: the file
// store of a home lab, the memory store) add a job to one shard (by a
// hash of its job key). The recent job keys of a shard find a second
// webhook of a job that counted already. A read sums all shards and all
// lane keys. The controller never deletes these keys, so all months
// stay (the bucket deletes the claims after 40 days).
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math/bits"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/internal/statelane"
	"github.com/jobvm/cli/provider"
)

// Shards is the number of state keys of one month.
const Shards = 32

// RecentPerShard is the number of recent job keys in one shard. With
// Shards, the counter finds a repeated job among the last 16,384 jobs
// (R-ST-3: 4096 before; a long job with more counts between its start
// and its end could count two times). A shard then has about 8 KB of
// keys ("j" and a job ID of 11 digits), and a read of the month total
// about 250 KB.
const RecentPerShard = 512

// RecentPerLane is the number of recent job keys in one lane key. A count
// that takes the open claim of a stopped count looks for the job key in
// the lane of that claim (countitem.go).
const RecentPerLane = 1024

// DefaultCacheTTL is how long a controller instance keeps the month total
// in memory before it reads the shards again.
const DefaultCacheTTL = 30 * time.Second

// DefaultTimeout limits one count (all retries).
const DefaultTimeout = 10 * time.Second

// Warning thresholds in percent of the limit.
var Thresholds = []int{80, 100}

// Kinds of runners.
const (
	KindVM         = "vm"
	KindPool       = "pool"
	KindServerless = "serverless"
	KindWorker     = "worker"
)

// Outcomes of Count.
const (
	Counted   = "counted"
	Duplicate = "duplicate"
	Failed    = "error"
)

// Counter reads and writes the job counts of one environment.
type Counter struct {
	Store provider.StateStore
	Env   string // the controller environment (JOBVM_ENV)
	// Limit is the job limit per month; 0: no limit set.
	Limit int64
	TTL   time.Duration // memory cache; 0: DefaultCacheTTL; negative: no cache
	// Timeout limits one Count, Total or WarnOnce; 0: DefaultTimeout.
	Timeout time.Duration

	mu       sync.Mutex
	month    string // the month of total
	total    int64
	totalAt  time.Time
	warned   map[string]bool
	warnedOf string

	reading *totalRead // a read of all shards that runs now (Total)

	// The counts that wait for a write, by shard key (writeCounts).
	qmu    sync.Mutex
	queues map[string]*countQueue

	// Lane is the lane that this instance tries first
	// (statelane.Lane.Want); 0: a random lane. Tests set it.
	Lane     int
	laneOnce sync.Once
	lane     *statelane.Lane
	marks    sync.WaitGroup // the done marks of the claims (countitem.go)
	gaps     statelane.Gaps // the last write of each key
}

func (c *Counter) lanes() *statelane.Lane {
	c.laneOnce.Do(func() { c.lane = &statelane.Lane{Store: c.Store, Prefix: c.prefix(), Want: c.Lane} })
	return c.lane
}

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

func (c *Counter) prefix() string {
	env := c.Env
	if env == "" {
		env = "production"
	}
	return "usage/" + keyUnsafe.ReplaceAllString(strings.ToLower(env), "-")
}

// ShardKey returns the state key of one shard of a month (YYYY-MM).
func (c *Counter) ShardKey(month string, i int) string {
	return fmt.Sprintf("%s/%s/%02d", c.prefix(), month, i)
}

func (c *Counter) warnKey(month string) string { return c.prefix() + "/" + month + "/warned" }

func (c *Counter) timeout() time.Duration {
	if c.Timeout <= 0 {
		return DefaultTimeout
	}
	return c.Timeout
}

func (c *Counter) ttl() time.Duration {
	if c.TTL == 0 {
		return DefaultCacheTTL
	}
	return c.TTL
}

// Month returns the UTC month of t as YYYY-MM.
func Month(t time.Time) string { return t.UTC().Format("2006-01") }

// shardDoc is the value of one shard key.
type shardDoc struct {
	Jobs   int64            `json:"jobs"`
	Kinds  map[string]int64 `json:"kinds,omitempty"`
	Recent []string         `json:"recent,omitempty"` // the newest job keys, the oldest first
}

func decodeShard(b []byte) shardDoc {
	var d shardDoc
	if len(b) > 0 {
		_ = json.Unmarshal(b, &d) // a bad value starts again from zero
	}
	return d
}

func shardOf(jobKey string) int {
	h := fnv.New32a()
	h.Write([]byte(jobKey))
	return int(h.Sum32() % Shards)
}

// Count adds one job to the month of at. jobKey identifies the job (see
// JobKey). A job key that counted already in this month gives Duplicate.
// The result is Counted, Duplicate or Failed (with the error).
func (c *Counter) Count(ctx context.Context, at time.Time, jobKey, kind string) (string, error) {
	if c == nil || c.Store == nil {
		return Failed, errors.New("usage: no counter")
	}
	if jobKey == "" {
		return Failed, errors.New("usage: no job key")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	month := Month(at)
	if provider.HasItemKeys(c.Store) {
		return c.countItem(ctx, month, jobKey, kind)
	}
	dup, err := c.add(ctx, c.ShardKey(month, shardOf(jobKey)), month, jobKey, kind, RecentPerShard)
	switch {
	case err != nil:
		return Failed, err
	case dup:
		return Duplicate, nil
	}
	return Counted, nil
}

// add queues one count for the shard or lane key and waits for its
// write. recent is the bound of the recent job keys of key. dup tells
// that key has the job key already.
func (c *Counter) add(ctx context.Context, key, month, jobKey, kind string, recent int) (dup bool, _ error) {
	op := &countOp{jobKey: jobKey, kind: kind, done: make(chan error, 1)}
	c.qmu.Lock()
	if c.queues == nil {
		c.queues = map[string]*countQueue{}
	}
	q := c.queues[key]
	if q == nil {
		q = &countQueue{recent: recent}
		c.queues[key] = q
	}
	q.ops = append(q.ops, op)
	if !q.writing {
		q.writing = true
		go c.writeCounts(context.WithoutCancel(ctx), key, month, q)
	}
	c.qmu.Unlock()
	select {
	case err := <-op.done:
		return op.dup, err
	case <-ctx.Done():
		// The count can still be written.
		return false, ctx.Err()
	}
}

// safeUpdate is provider.UpdateState. A panic of the store becomes an
// error: the write runs in its own goroutine, and a bug of a store must
// not stop the process (each caller gets the error).
func safeUpdate(ctx context.Context, st provider.StateStore, key string, fn func([]byte) ([]byte, error)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("usage: state store panic: %v", r)
		}
	}()
	return provider.UpdateState(ctx, st, key, fn)
}

// CountWriteGap is the wait between two writes of one shard key in a
// burst of counts. GCS allows about one write per second on one object.
var CountWriteGap = time.Second

// countQueue holds the counts of one shard key that wait for a write.
// While one goroutine writes, more counts come in; the next write takes
// all of them (a group commit). Before, a burst of 2,000 job starts
// (scalebench, a study) got GCS 429 on the
// 32 shards, and 841 jobs were not counted.
type countQueue struct {
	ops     []*countOp
	writing bool
	recent  int // the bound of the recent job keys of the key
}

type countOp struct {
	jobKey, kind string
	dup          bool
	done         chan error
}

// writeCounts writes the queued counts of key until the queue is empty.
func (c *Counter) writeCounts(ctx context.Context, key, month string, q *countQueue) {
	var batch []*countOp
	defer func() {
		if r := recover(); r != nil {
			err := reqwork.Panic("the write of the job count", r)
			c.qmu.Lock()
			ops := append(batch, q.ops...)
			q.ops, q.writing = nil, false
			delete(c.queues, key)
			c.qmu.Unlock()
			for _, o := range ops {
				select {
				case o.done <- err:
				default: // it has its answer
				}
			}
		}
	}()
	for {
		if provider.HasItemKeys(c.Store) { // GCS: one write a second on one object
			c.gaps.Wait(ctx, key, CountWriteGap)
		}
		c.qmu.Lock()
		batch = q.ops
		q.ops = nil
		if len(batch) == 0 {
			q.writing = false
			delete(c.queues, key)
			c.qmu.Unlock()
			return
		}
		c.qmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, c.timeout())
		fn := func(b []byte) ([]byte, error) {
			d := decodeShard(b)
			changed := false
			for _, op := range batch {
				// The store can call fn again after a conflict.
				op.dup = slices.Contains(d.Recent, op.jobKey)
				if op.dup {
					continue
				}
				changed = true
				d.Jobs++
				if op.kind != "" {
					if d.Kinds == nil {
						d.Kinds = map[string]int64{}
					}
					d.Kinds[op.kind]++
				}
				d.Recent = append(d.Recent, op.jobKey)
			}
			if !changed {
				return b, nil
			}
			if n := len(d.Recent) - q.recent; n > 0 {
				d.Recent = append([]string(nil), d.Recent[n:]...)
			}
			return json.Marshal(d)
		}
		// UpdateState retries 5 times on a conflict. Several instances
		// can write one shard, so try a few rounds with a random pause.
		var err error
		for round := range 4 {
			if err = safeUpdate(wctx, c.Store, key, fn); err == nil || !errors.Is(err, provider.ErrStateConflict) {
				break
			}
			pause := time.Duration(50+rand.IntN(200)*(round+1)) * time.Millisecond
			select {
			case <-wctx.Done():
				err = fmt.Errorf("%w (%v)", err, wctx.Err())
			case <-time.After(pause):
			}
			if wctx.Err() != nil {
				break
			}
		}
		cancel()
		c.gaps.Wrote(key, CountWriteGap)
		if err == nil {
			n := int64(0)
			for _, op := range batch {
				if !op.dup {
					n++
				}
			}
			c.mu.Lock()
			if !c.totalAt.IsZero() && c.month == month {
				c.total += n // this instance sees its own counts at once
			}
			c.mu.Unlock()
		}
		// A burst: more counts came during the write. Look before the
		// answers go out, so that the next count of a caller after its
		// answer does not wait.
		c.qmu.Lock()
		more := len(q.ops) > 0
		c.qmu.Unlock()
		for _, op := range batch {
			op.done <- err
		}
		if more {
			t := time.NewTimer(CountWriteGap)
			select {
			case <-ctx.Done():
			case <-t.C:
			}
			t.Stop()
		}
	}
}

// JobKey returns the key of a job for the dedup rule: the GitHub job ID,
// or for a scale set runner (no job ID) the runner name.
func JobKey(jobID int64, runnerName string) string {
	if jobID != 0 {
		return fmt.Sprintf("j%d", jobID)
	}
	if runnerName != "" {
		return "r" + runnerName
	}
	return ""
}

// GitLabJobKey returns the job key of a GitLab job for Count: "gl",
// the project ID, "-" and the job ID. The "gl" keeps the key apart from
// the key of a GitHub job (JobKey "j<ID>"): the IDs of the two forges can
// be the same number.
func GitLabJobKey(projectID, jobID int64) string {
	if jobID <= 0 {
		return ""
	}
	return fmt.Sprintf("gl%d-%d", max(projectID, 0), jobID)
}

// MonthCount is the count of one month.
type MonthCount struct {
	Month string           `json:"month"` // YYYY-MM (UTC)
	Jobs  int64            `json:"jobs"`
	Kinds map[string]int64 `json:"kinds,omitempty"`
	// NotFound is the number of shard and lane keys that the list of the
	// store has, but that two reads did not find. Jobs is then too low.
	NotFound int `json:"counts_not_found,omitempty"`
}

// ReadParallel is the number of shard reads of ReadMonth at the same
// time (R6 of the scalability study: 32 reads one after the other took
// about 0.6 s at 20 ms for each read).
const ReadParallel = 8

// ReportParallel is the same for BuildReport. A person waits for it, often
// far from the bucket (0.3 s for each read), and it runs seldom.
const ReportParallel = 32

// errReadPanic is the result of a month read that panicked, for the
// callers that waited for it.
var errReadPanic = errors.New("usage: the month read stopped with a panic")

// ReadMonth reads all shards and lane keys of one month (no cache), with
// ReadParallel reads at the same time.
func ReadMonth(ctx context.Context, st provider.StateStore, env, month string) (MonthCount, error) {
	return readMonth(ctx, st, env, month, nil, ReadParallel)
}

// existingKeys returns the usage keys that exist, from one list of the
// store. nil: not known, because the store cannot list or refused it.
func existingKeys(ctx context.Context, st provider.StateStore, env string) map[string]bool {
	l, ok := st.(provider.StateLister)
	if !ok {
		return nil
	}
	keys, err := l.ListKeys(ctx, (&Counter{Env: env}).prefix()+"/")
	if err != nil {
		return nil
	}
	exist := make(map[string]bool, len(keys))
	for _, k := range keys {
		exist[k] = true
	}
	return exist
}

// readMonth is ReadMonth. When exist is not nil, it does not read a key
// that is not in exist. It reads a key of exist that has no value one time
// more, and then counts it in NotFound. It makes at most parallel reads at
// the same time.
func readMonth(ctx context.Context, st provider.StateStore, env, month string, exist map[string]bool, parallel int) (MonthCount, error) {
	c := &Counter{Store: st, Env: env}
	m := MonthCount{Month: month}
	keys := make([]string, Shards)
	for i := range keys {
		keys[i] = c.ShardKey(month, i)
	}
	keys = append(keys, statelane.Keys(c.prefix(), month, statelane.Lanes)...)
	if exist != nil {
		keys = slices.DeleteFunc(keys, func(k string) bool { return !exist[k] })
	}
	vals, errs := provider.GetMany(ctx, st, keys, parallel)
	if exist != nil {
		var again []int
		var gone []string
		for i := range keys {
			if errs[i] == nil && vals[i] == nil {
				again, gone = append(again, i), append(gone, keys[i])
			}
		}
		v, e := provider.GetMany(ctx, st, gone, parallel)
		for j, i := range again {
			vals[i], errs[i] = v[j], e[j]
			if e[j] == nil && v[j] == nil {
				m.NotFound++
			}
		}
	}
	for i := range keys {
		if errs[i] != nil {
			return MonthCount{}, errs[i]
		}
		d := decodeShard(vals[i])
		m.Jobs += d.Jobs
		for k, v := range d.Kinds {
			if m.Kinds == nil {
				m.Kinds = map[string]int64{}
			}
			m.Kinds[k] += v
		}
	}
	return m, nil
}

// Total returns the count of the UTC month of now. It reads all shards of
// the month, or uses the memory cache.
func (c *Counter) Total(ctx context.Context, now time.Time) (int64, error) {
	month := Month(now)
	c.mu.Lock()
	if ttl := c.ttl(); ttl > 0 && !c.totalAt.IsZero() && now.Sub(c.totalAt) < ttl && c.month == month {
		n := c.total
		c.mu.Unlock()
		return n, nil
	}
	if r := c.reading; r != nil && r.month == month {
		// Another caller reads the shards now: use its result. Before,
		// each caller with an old cache read all 32 shards (in a burst
		// of 100 jobs: 1,316 reads, the scalability study).
		c.mu.Unlock()
		select {
		case <-r.done:
			return r.n, r.err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	r := &totalRead{month: month, done: make(chan struct{})}
	c.reading = r
	c.mu.Unlock()
	// Other callers wait for this read: the end of the context of this
	// caller must not end it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout())
	defer cancel()
	// The end of the read is deferred: a panic in the read must not keep
	// c.reading set. A recover up the stack (net/http) then left each
	// later caller of the month waiting for r.done until its context
	// ended.
	var m MonthCount
	err := errReadPanic
	func() {
		defer func() {
			c.mu.Lock()
			if err == nil {
				c.month, c.total, c.totalAt = month, m.Jobs, now
			}
			r.n, r.err = m.Jobs, err
			// At a month change, c.reading can be the read of the
			// new month. Only this read clears its own mark.
			if c.reading == r {
				c.reading = nil
			}
			c.mu.Unlock()
			close(r.done)
		}()
		m, err = ReadMonth(ctx, c.Store, c.Env, month)
	}()
	if err != nil {
		return 0, err
	}
	return m.Jobs, nil
}

// totalRead is a read of all shards that other callers of Total wait for.
type totalRead struct {
	month string
	n     int64
	err   error
	done  chan struct{}
}

// Crossed returns the thresholds (percent of limit) that count reached.
// No limit (0 or less) gives none.
func Crossed(count, limit int64) []int {
	if limit <= 0 || count <= 0 {
		return nil
	}
	var out []int
	cHi, cLo := bits.Mul64(uint64(count), 100)
	for _, t := range Thresholds {
		lHi, lLo := bits.Mul64(uint64(limit), uint64(t))
		if cHi > lHi || (cHi == lHi && cLo >= lLo) {
			out = append(out, t)
		}
	}
	return out
}

// WarnOnce tells if the warning with this key was not logged yet in the
// month of now, and marks it. Only one controller instance gets true for
// one key and month (a version check in the store).
//
// A store error gives true and the error, and a mark in the memory of
// this instance. The caller then warns once in this instance: before, a
// store write that failed gave no warning, and the operator did not see
// the threshold. Another instance can warn again after the store works.
func (c *Counter) WarnOnce(ctx context.Context, key string, now time.Time) (bool, error) {
	month := Month(now)
	c.mu.Lock()
	if c.warnedOf != month {
		c.warned, c.warnedOf = map[string]bool{}, month
	}
	if c.warned[key] {
		c.mu.Unlock()
		return false, nil
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	first := false
	err := provider.UpdateState(ctx, c.Store, c.warnKey(month), func(b []byte) ([]byte, error) {
		first = false // the store can call fn again after a conflict
		m := provider.StateMap[time.Time](b)
		if _, ok := m[key]; ok {
			return b, nil
		}
		m[key] = now.UTC()
		first = true
		return json.Marshal(m)
	})
	if err != nil {
		first = true
	}
	c.mu.Lock()
	if c.warnedOf == month {
		c.warned[key] = true
	}
	c.mu.Unlock()
	return first, err
}

// Tier is one license tier: the jobs per month. Max 0 is unlimited.
type Tier struct {
	Name string `json:"name"`
	Max  int64  `json:"max_jobs_per_month"` // 0: no limit
}

// Tiers are the license tiers by jobs per month, the smallest first.
var Tiers = []Tier{
	{Name: "up to 50,000 jobs per month", Max: 50_000},
	{Name: "up to 200,000 jobs per month", Max: 200_000},
	{Name: "up to 500,000 jobs per month", Max: 500_000},
	{Name: "unlimited jobs per month", Max: 0},
}

// TierFor returns the smallest tier that holds jobs per month.
func TierFor(jobs int64) Tier {
	for _, t := range Tiers {
		if t.Max == 0 || jobs <= t.Max {
			return t
		}
	}
	return Tiers[len(Tiers)-1]
}

// Report levels.
const (
	LevelOK      = "ok"      // no limit, or under 80% of the limit
	LevelWarning = "warning" // 80% of the limit or more
	LevelOver    = "over"    // 100% of the limit or more
)

// Report is the usage of an install: the doctor check and "jobvm usage"
// show it.
type Report struct {
	Now   time.Time `json:"now"`
	Month string    `json:"month"` // the current UTC month
	Jobs  int64     `json:"jobs"`  // the count of the current month
	Limit int64     `json:"limit"` // 0: no limit set
	// Percent is Jobs / Limit x 100; 0 without a limit.
	Percent float64 `json:"percent"`
	Level   string  `json:"level"`
	// Peak is the month with the most jobs in Months, and Tier the
	// smallest tier that holds it.
	Peak MonthCount `json:"peak"`
	Tier Tier       `json:"tier"`
	// Months are the counts, the current month first.
	Months []MonthCount `json:"months"`
	// NotFound is the sum of NotFound of the months. When it is not 0,
	// the counts are incomplete.
	NotFound int `json:"counts_not_found,omitempty"`
}

// BuildReport reads the last n months (the current month included) and
// makes a report. A month has 64 keys, and most of them do not exist: with
// a store that can list its keys, it reads only the keys that exist.
func BuildReport(ctx context.Context, st provider.StateStore, env string, limit int64, n int, now time.Time) (Report, error) {
	if n < 1 {
		n = 1
	}
	now = now.UTC()
	r := Report{Now: now, Month: Month(now), Limit: limit, Level: LevelOK}
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	exist := existingKeys(ctx, st, env)
	for i := range n {
		m, err := readMonth(ctx, st, env, Month(first.AddDate(0, -i, 0)), exist, ReportParallel)
		if err != nil {
			return Report{}, err
		}
		r.Months = append(r.Months, m)
		r.NotFound += m.NotFound
		if m.Jobs > r.Peak.Jobs || r.Peak.Month == "" {
			r.Peak = m
		}
	}
	r.Jobs = r.Months[0].Jobs
	r.Tier = TierFor(r.Peak.Jobs)
	if limit > 0 {
		r.Percent = float64(r.Jobs) * 100 / float64(limit)
		switch c := Crossed(r.Jobs, limit); len(c) {
		case 0:
		case 1:
			r.Level = LevelWarning
		default:
			r.Level = LevelOver
		}
	}
	return r, nil
}

// Summary is the one-line summary of a report. It names the months with
// an incomplete count.
func (r Report) Summary() string {
	s := fmt.Sprintf("%d jobs in %s (UTC); no limit set", r.Jobs, r.Month)
	if r.Limit > 0 {
		s = fmt.Sprintf("%d of %d jobs in %s (UTC): %.1f%% of the limit", r.Jobs, r.Limit, r.Month, r.Percent)
	}
	var months []string
	for _, m := range r.Months {
		if m.NotFound > 0 {
			months = append(months, m.Month)
		}
	}
	if len(months) > 0 {
		s += "; the count is incomplete for " + strings.Join(months, ", ")
	}
	return s
}

// NotFoundText tells why a count is incomplete. "": the counts are
// complete.
func (r Report) NotFoundText() string {
	switch r.NotFound {
	case 0:
		return ""
	case 1:
		return "1 job count is in the list of the state store, but the read did not find it"
	}
	return fmt.Sprintf("%d job counts are in the list of the state store, but the read did not find them", r.NotFound)
}

// Lines are the detail lines of a report: the limit, the first n months
// and the tier. setting names the limit setting (for example the
// Terraform variable).
func (r Report) Lines(n int, setting string) []string {
	var out []string
	if r.Limit > 0 {
		out = append(out, fmt.Sprintf("limit: %d jobs per month (soft: it only warns)", r.Limit))
	} else {
		out = append(out, fmt.Sprintf("limit: none set (%s = 0)", setting))
	}
	for i, m := range r.Months {
		if i >= n {
			break
		}
		l := fmt.Sprintf("%s: %d jobs", m.Month, m.Jobs)
		if m.NotFound > 0 {
			l += " (incomplete)"
		}
		out = append(out, l)
	}
	if t := r.NotFoundText(); t != "" {
		out = append(out, t)
	}
	out = append(out, fmt.Sprintf("tier for the peak month %s (%d jobs): %s", r.Peak.Month, r.Peak.Jobs, r.Tier.Name))
	return out
}
