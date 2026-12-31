// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package spend has the spend controls of the controller: the estimated
// spend per day and per month (the ledger), the spend limits, and the
// budget stop from a Cloud Billing budget notification. See
// docs/spend-controls.md.
//
// The ledger adds the cost estimate of each VM when the controller
// deletes the VM (internal/cost: list price x VM life). A VM that still
// runs does not count until it ends. Days and months are UTC.
//
// Storage (provider.StateStore, shared by all controller instances):
//
//	spend/<env>/<yyyy-mm>/lNN    the key of one controller instance (internal/statelane): the sum per day and per owner
//	spend/<env>/<yyyy-mm>/oNN    the owner mark of lane NN
//	spend/<env>/<yyyy-mm>/<nn>   an old shard of the month (read; written only when no lane can be taken)
//	spend/<env>/<yyyy-mm>/warned the soft warnings that were logged in the month
//	spend/<env>/stop             the budget stop
//
// Each controller instance adds to its own lane key, and a group commit
// writes it at most once a second (GCS allows about one write per second
// for one object). Before, all instances wrote the same Shards keys: with
// 3 instances, a burst of 2,000 job ends got 1,988 answers HTTP 429 and
// 970 adds were lost (scalability study 2026-11). A read sums the shards
// and all lane keys of the month. It has no cloud SDK imports.
package spend

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/internal/statelane"
	"github.com/jobvm/cli/provider"
)

// Shards is the number of the old shard keys of one month. A read sums
// them; an add writes one only when Join of a lane fails.
const Shards = 8

// DefaultSoftRatio is the share of a limit at which the controller logs a
// warning (once for each limit and period).
const DefaultSoftRatio = 0.8

// DefaultCacheTTL is how long a controller instance keeps the totals and
// the stop state in memory before it reads them again.
const DefaultCacheTTL = 30 * time.Second

// Limits are the spend settings. A zero value is "off".
type Limits struct {
	DailyUSD   float64 // estimated spend of the UTC day; 0: off
	MonthlyUSD float64 // estimated spend of the UTC month; 0: off
	// OwnerMonthlyUSD is the monthly limit per GitHub owner (lowercase
	// owner name). Owners without an entry have no own limit.
	OwnerMonthlyUSD map[string]float64
	// SoftRatio is the share of a limit for the warning. 0 means
	// DefaultSoftRatio.
	SoftRatio float64
	// BudgetStopRatio is the share of the cloud budget (cost / budget)
	// that stops new jobs. 0 means 1.0 (100%).
	BudgetStopRatio float64
}

// On tells if a controller-side limit is set.
func (l Limits) On() bool {
	return l.DailyUSD > 0 || l.MonthlyUSD > 0 || len(l.OwnerMonthlyUSD) > 0
}

func (l Limits) soft() float64 {
	if l.SoftRatio <= 0 {
		return DefaultSoftRatio
	}
	return l.SoftRatio
}

// StopRatio returns the budget stop ratio with its default.
func (l Limits) StopRatio() float64 {
	if l.BudgetStopRatio <= 0 {
		return 1
	}
	return l.BudgetStopRatio
}

// Problems returns the settings that do not fit together. An empty list
// means the settings are consistent. jobvm doctor and the controller
// start use it.
func (l Limits) Problems() []string {
	var out []string
	neg := func(name string, v float64) {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			out = append(out, fmt.Sprintf("%s is %v; use 0 (off) or a positive amount", name, v))
		}
	}
	neg("spend_limit_daily_usd", l.DailyUSD)
	neg("spend_limit_monthly_usd", l.MonthlyUSD)
	if l.DailyUSD > 0 && l.MonthlyUSD > 0 && l.DailyUSD > l.MonthlyUSD {
		out = append(out, fmt.Sprintf("spend_limit_daily_usd (%.2f) is more than spend_limit_monthly_usd (%.2f); the daily limit never applies", l.DailyUSD, l.MonthlyUSD))
	}
	owners := make([]string, 0, len(l.OwnerMonthlyUSD))
	for o := range l.OwnerMonthlyUSD {
		owners = append(owners, o)
	}
	slices.Sort(owners)
	for _, o := range owners {
		v := l.OwnerMonthlyUSD[o]
		switch {
		case v <= 0 || math.IsNaN(v) || math.IsInf(v, 0):
			out = append(out, fmt.Sprintf("spend_limit_owners[%s] is %v; use a positive amount or remove the entry", o, v))
		case l.MonthlyUSD > 0 && v > l.MonthlyUSD:
			out = append(out, fmt.Sprintf("spend_limit_owners[%s] (%.2f) is more than spend_limit_monthly_usd (%.2f); the owner limit never applies", o, v, l.MonthlyUSD))
		}
	}
	if l.SoftRatio < 0 || l.SoftRatio >= 1 {
		out = append(out, fmt.Sprintf("spend_soft_percent is %v%%; use a value from 1 to 99", l.SoftRatio*100))
	}
	if l.BudgetStopRatio < 0 {
		out = append(out, fmt.Sprintf("budget_stop_percent is %v%%; use a positive value", l.BudgetStopRatio*100))
	}
	return out
}

// ParseOwnerLimits reads "owner=USD,owner=USD" (JOBVM_SPEND_LIMIT_OWNERS).
// Owner names are lowercase in the result.
func ParseOwnerLimits(s string) (map[string]float64, error) {
	out := map[string]float64{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		if !ok || k == "" {
			return nil, fmt.Errorf("owner limit %q: want owner=USD", part)
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return nil, fmt.Errorf("owner limit %q: %v", part, err)
		}
		out[k] = f
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// FormatOwnerLimits is the reverse of ParseOwnerLimits (sorted).
func FormatOwnerLimits(m map[string]float64) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.FormatFloat(m[k], 'f', -1, 64)
	}
	return strings.Join(parts, ",")
}

// Totals is the estimated spend at one time.
type Totals struct {
	Date   string             `json:"date"`  // the UTC day, YYYY-MM-DD
	Month  string             `json:"month"` // the UTC month, YYYY-MM
	DayUSD float64            `json:"day_usd"`
	MonUSD float64            `json:"month_usd"`
	Owners map[string]float64 `json:"owners,omitempty"` // month spend per owner
}

// shardDoc is the value of one shard key.
type shardDoc struct {
	Days   map[string]float64 `json:"days"`             // "01".."31" -> USD
	Owners map[string]float64 `json:"owners,omitempty"` // owner -> USD of the month
}

// Ledger reads and writes the spend state of one environment.
type Ledger struct {
	Parallel int // the reads at the same time; 0: readParallel
	Store    provider.StateStore
	Env      string        // the controller environment (JOBVM_ENV)
	TTL      time.Duration // memory cache; 0: DefaultCacheTTL; negative: no cache
	// Lane is the lane that this instance tries first (statelane.Lane.Want);
	// 0: a random lane. Tests set it.
	Lane int

	dmu    sync.Mutex
	months map[string]monthDays // DaySums, by month

	mu       sync.Mutex
	tot      Totals
	totAt    time.Time
	stop     Stop
	stopAt   time.Time
	stopFail bool // the last read of the stop failed (a negative cache entry)
	warned   map[string]bool
	warnedOf string // the month of warned

	// The adds that wait for a write, by shard key (group commit).
	qmu    sync.Mutex
	queues map[string]*addQueue

	laneOnce sync.Once
	lane     *statelane.Lane
	gaps     statelane.Gaps // the last write of each key
}

func (l *Ledger) lanes() *statelane.Lane {
	l.laneOnce.Do(func() { l.lane = &statelane.Lane{Store: l.Store, Prefix: l.prefix(), Want: l.Lane} })
	return l.lane
}

// addQueue holds the adds of one shard key that wait for a write. While
// one goroutine writes, more adds come in; the next write takes all of
// them. A burst of job ends then makes a few writes to the key, not one
// write for each job. Before, a burst of 1,000 job ends in 60 s got
// HTTP 429 on the 8 shard keys, and each cleanup task waited for the
// retries (the scalability study).
type addQueue struct {
	adds    []pendingAdd
	writing bool
}

type pendingAdd struct {
	day, owner string
	usd        float64
	month      string
	date       string
	done       chan error
}

var keyUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

func (l *Ledger) prefix() string {
	env := l.Env
	if env == "" {
		env = "production"
	}
	return "spend/" + keyUnsafe.ReplaceAllString(strings.ToLower(env), "-")
}

// ShardKey returns the state key of one shard of a month (YYYY-MM).
func (l *Ledger) ShardKey(month string, i int) string {
	return fmt.Sprintf("%s/%s/%02d", l.prefix(), month, i)
}

// StopKey returns the state key of the budget stop.
func (l *Ledger) StopKey() string { return l.prefix() + "/stop" }

func (l *Ledger) warnKey(month string) string { return l.prefix() + "/" + month + "/warned" }

func (l *Ledger) ttl() time.Duration {
	if l.TTL == 0 {
		return DefaultCacheTTL
	}
	return l.TTL
}

// Add adds usd to the day of at, for owner. id selects the shard (the
// job ID, or any number).
func (l *Ledger) Add(ctx context.Context, at time.Time, owner string, usd float64, id int64) error {
	if usd <= 0 || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return nil
	}
	at = at.UTC()
	key, err := l.lanes().Join(ctx, at.Format("2006-01"))
	if err != nil {
		// The old shard key: a read sums it too. It can get HTTP 429
		// with several instances, but the add is not lost.
		// Use uint64 modulo so math.MinInt64 cannot produce a negative shard.
		key = l.ShardKey(at.Format("2006-01"), int(uint64(id)%uint64(Shards)))
	}
	p := pendingAdd{day: at.Format("02"), owner: strings.ToLower(owner), usd: usd, month: at.Format("2006-01"),
		date: at.Format(time.DateOnly), done: make(chan error, 1)}
	l.qmu.Lock()
	if l.queues == nil {
		l.queues = map[string]*addQueue{}
	}
	q := l.queues[key]
	if q == nil {
		q = &addQueue{}
		l.queues[key] = q
	}
	q.adds = append(q.adds, p)
	if !q.writing {
		q.writing = true
		// The writer has no deadline of one caller: each caller waits
		// with its own context.
		go l.writeAdds(context.WithoutCancel(ctx), key, q)
	}
	l.qmu.Unlock()
	select {
	case err := <-p.done:
		return err
	case <-ctx.Done():
		// The add can still be written.
		return ctx.Err()
	}
}

// safeUpdate is provider.UpdateState. A panic of the store becomes an
// error: the write runs in its own goroutine, and a bug of a store must
// not stop the process (each caller gets the error).
func safeUpdate(ctx context.Context, st provider.StateStore, key string, fn func([]byte) ([]byte, error)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("spend: state store panic: %v", r)
		}
	}()
	return provider.UpdateState(ctx, st, key, fn)
}

// AddWriteGap is the wait between two writes of one shard key in a burst
// of adds. GCS allows about one write per second on one object.
var AddWriteGap = time.Second

// addWriteTimeout limits one write of the queued adds (all retries).
const addWriteTimeout = 20 * time.Second

// writeAdds writes the adds of q to key until q is empty. Each add gets
// the result of the write that holds it.
func (l *Ledger) writeAdds(ctx context.Context, key string, q *addQueue) {
	var batch []pendingAdd
	defer func() {
		if r := recover(); r != nil {
			err := reqwork.Panic("the write of the spend", r)
			l.qmu.Lock()
			ops := append(batch, q.adds...)
			q.adds, q.writing = nil, false
			delete(l.queues, key)
			l.qmu.Unlock()
			for _, o := range ops {
				select {
				case o.done <- err:
				default: // it has its answer
				}
			}
		}
	}()
	for {
		if provider.HasItemKeys(l.Store) { // GCS: one write a second on one object
			l.gaps.Wait(ctx, key, AddWriteGap)
		}
		l.qmu.Lock()
		batch = q.adds
		q.adds = nil
		if len(batch) == 0 {
			q.writing = false
			delete(l.queues, key)
			l.qmu.Unlock()
			return
		}
		l.qmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, addWriteTimeout)
		err := safeUpdate(wctx, l.Store, key, func(b []byte) ([]byte, error) {
			d := decodeShard(b)
			for _, p := range batch {
				d.Days[p.day] = round6(d.Days[p.day] + p.usd)
				if p.owner != "" {
					if d.Owners == nil {
						d.Owners = map[string]float64{}
					}
					d.Owners[p.owner] = round6(d.Owners[p.owner] + p.usd)
				}
			}
			return json.Marshal(d)
		})
		cancel()
		l.gaps.Wrote(key, AddWriteGap)
		if err == nil {
			l.mu.Lock()
			for _, p := range batch {
				if l.totAt.IsZero() || l.tot.Month != p.month {
					continue
				}
				// This instance sees its own write at once.
				if l.tot.Date == p.date {
					l.tot.DayUSD += p.usd
				}
				l.tot.MonUSD += p.usd
				if p.owner != "" {
					if l.tot.Owners == nil {
						l.tot.Owners = map[string]float64{}
					}
					l.tot.Owners[p.owner] += p.usd
				}
			}
			l.mu.Unlock()
		}
		// More adds came during the write: wait for the write gap of the
		// object, so that the next write takes all adds of the gap and
		// does not get HTTP 429. A single add (no burst) never waits. Look
		// before the answers go out, so that the next add of a caller
		// after its answer does not wait.
		l.qmu.Lock()
		more := len(q.adds) > 0
		l.qmu.Unlock()
		for _, p := range batch {
			p.done <- err
		}
		if more {
			t := time.NewTimer(AddWriteGap)
			select {
			case <-ctx.Done():
			case <-t.C:
			}
			t.Stop()
		}
	}
}

func decodeShard(b []byte) shardDoc {
	var d shardDoc
	if len(b) > 0 {
		_ = json.Unmarshal(b, &d) // a bad value starts again from zero
	}
	if d.Days == nil {
		d.Days = map[string]float64{}
	}
	return d
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// Totals returns the spend of the UTC day and month of now. It reads all
// shards of the month, or uses the memory cache.
func (l *Ledger) Totals(ctx context.Context, now time.Time) (Totals, error) {
	now = now.UTC()
	date, month := now.Format(time.DateOnly), now.Format("2006-01")
	l.mu.Lock()
	if ttl := l.ttl(); ttl > 0 && !l.totAt.IsZero() && now.Sub(l.totAt) < ttl && l.tot.Date == date {
		t := l.tot
		t.Owners = cloneMap(t.Owners)
		l.mu.Unlock()
		return t, nil
	}
	l.mu.Unlock()
	t := Totals{Date: date, Month: month}
	day := now.Format("02")
	keys := l.monthKeys(month)
	vals, errs := provider.GetMany(ctx, l.Store, keys, cmp.Or(l.Parallel, readParallel))
	for i := range keys {
		if errs[i] != nil {
			return Totals{}, errs[i]
		}
		d := decodeShard(vals[i])
		t.DayUSD += d.Days[day]
		for _, v := range d.Days {
			t.MonUSD += v
		}
		for o, v := range d.Owners {
			if t.Owners == nil {
				t.Owners = map[string]float64{}
			}
			t.Owners[o] += v
		}
	}
	t.DayUSD, t.MonUSD = round6(t.DayUSD), round6(t.MonUSD)
	for o, v := range t.Owners {
		t.Owners[o] = round6(v)
	}
	l.mu.Lock()
	l.tot, l.totAt = t, now
	l.tot.Owners = cloneMap(t.Owners)
	l.mu.Unlock()
	return t, nil
}

// DaysTTL is how long DaySums keeps a month in memory.
const DaysTTL = 5 * time.Minute

// monthDays are the sums of the days of one month.
type monthDays struct {
	days map[string]float64 // YYYY-MM-DD -> USD
	at   time.Time
}

// DaySums returns the spend of each UTC day (YYYY-MM-DD) of the months
// that the last n days of now are in, and the time of the oldest read. A
// day with no spend has no entry. It is for a page that shows the days:
// it keeps a month for DaysTTL and has no part in the limits (Totals).
func (l *Ledger) DaySums(ctx context.Context, now time.Time, n int) (map[string]float64, time.Time, error) {
	now = now.UTC()
	months := []string{now.Format("2006-01")}
	for i := 1; i < n; i++ {
		if m := now.AddDate(0, 0, -i).Format("2006-01"); m != months[len(months)-1] {
			months = append(months, m)
		}
	}
	out, at := map[string]float64{}, now
	for _, m := range months {
		l.dmu.Lock()
		md, ok := l.months[m]
		l.dmu.Unlock()
		if !ok || now.Sub(md.at) >= DaysTTL {
			keys := l.monthKeys(m)
			vals, errs := provider.GetMany(ctx, l.Store, keys, cmp.Or(l.Parallel, readParallel))
			md = monthDays{days: map[string]float64{}, at: now}
			for i := range keys {
				if errs[i] != nil {
					return nil, time.Time{}, errs[i]
				}
				for d, v := range decodeShard(vals[i]).Days {
					md.days[m+"-"+d] += v
				}
			}
			l.dmu.Lock()
			if l.months == nil {
				l.months = map[string]monthDays{}
			}
			for old := range l.months {
				if !slices.Contains(months, old) {
					delete(l.months, old)
				}
			}
			l.months[m] = md
			l.dmu.Unlock()
		}
		if md.at.Before(at) {
			at = md.at
		}
		for d, v := range md.days {
			out[d] = round6(v)
		}
	}
	return out, at, nil
}

// readParallel is the number of key reads of Totals at the same time.
const readParallel = 8

// monthKeys returns the keys of a month that can have a sum: the old
// shards and the lane keys.
func (l *Ledger) monthKeys(month string) []string {
	keys := make([]string, 0, Shards+statelane.Lanes)
	for i := range Shards {
		keys = append(keys, l.ShardKey(month, i))
	}
	return append(keys, statelane.Keys(l.prefix(), month, statelane.Lanes)...)
}

func cloneMap(m map[string]float64) map[string]float64 {
	if m == nil {
		return nil
	}
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// WarnOnce tells if the soft warning with this key was not logged yet in
// the month of now, and marks it. Only one controller instance gets true
// for one key and month (a version check in the store).
func (l *Ledger) WarnOnce(ctx context.Context, key string, now time.Time) (bool, error) {
	month := now.UTC().Format("2006-01")
	l.mu.Lock()
	if l.warnedOf != month {
		l.warned, l.warnedOf = map[string]bool{}, month
	}
	if l.warned[key] {
		l.mu.Unlock()
		return false, nil
	}
	l.mu.Unlock()
	first := false
	err := provider.UpdateState(ctx, l.Store, l.warnKey(month), func(b []byte) ([]byte, error) {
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
		return false, err
	}
	l.mu.Lock()
	// The month can change during the store write: then warned is the
	// map of the next month, and the mark of this month must not go into
	// it (as Counter.WarnOnce of internal/usage).
	if l.warnedOf == month {
		l.warned[key] = true
	}
	l.mu.Unlock()
	return first, nil
}

// Stop is the budget stop state.
type Stop struct {
	Stopped bool      `json:"stopped"`
	Reason  string    `json:"reason,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	// Until is the end of the budget month: the stop ends then.
	Until time.Time `json:"until,omitzero"`
	// The last budget notification.
	LastNotice   time.Time `json:"last_notice,omitzero"`
	CostAmount   float64   `json:"cost_amount,omitempty"`
	BudgetAmount float64   `json:"budget_amount,omitempty"`
	Currency     string    `json:"currency,omitempty"`
	// Resume by an operator (jobvm spend resume). The budget does not stop
	// new jobs again before ResumedUntil (the end of that budget month).
	ResumedAt    time.Time `json:"resumed_at,omitzero"`
	ResumedBy    string    `json:"resumed_by,omitempty"`
	ResumedUntil time.Time `json:"resumed_until,omitzero"`
}

// Active tells if the stop refuses new jobs at now.
func (s Stop) Active(now time.Time) bool {
	return s.Stopped && (s.Until.IsZero() || now.Before(s.Until))
}

// ErrStale tells that the last read of the budget stop failed: the
// state is the last good state of this Ledger (or no stop) from the
// negative cache. The first call after the read error gets the error of
// the store. The next calls in the TTL get ErrStale with no read. A
// caller treats both as a read error. It need not log ErrStale again.
var ErrStale = errors.New("spend: the last read of the budget stop failed; this is the last known state")

// GetStop returns the stop state (memory cache for the TTL). On a read
// error it returns the last good state (or no stop) and the error, and
// it keeps that state in the cache for the TTL: a hung store then costs
// one read and one error in each TTL, not one for each launch. A call
// in the TTL after a read error returns the cached state and ErrStale,
// so that no caller takes the last known state as a good read.
func (l *Ledger) GetStop(ctx context.Context, now time.Time) (Stop, error) {
	l.mu.Lock()
	if ttl := l.ttl(); ttl > 0 && !l.stopAt.IsZero() && now.Sub(l.stopAt) < ttl {
		s, failed := l.stop, l.stopFail
		l.mu.Unlock()
		if failed {
			return s, ErrStale
		}
		return s, nil
	}
	l.mu.Unlock()
	b, _, err := l.Store.Get(ctx, l.StopKey())
	if err != nil {
		// One lock section: keep l.stop, because a good read or a write
		// of another caller during this read can have made it newer.
		l.mu.Lock()
		l.stopAt, l.stopFail = now, true
		last := l.stop
		l.mu.Unlock()
		return last, err
	}
	s := decodeStop(b)
	l.setStopCache(s, now)
	return s, nil
}

func decodeStop(b []byte) Stop {
	var s Stop
	if len(b) > 0 {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// setStopCache keeps a good state: from a read or a write of the store.
func (l *Ledger) setStopCache(s Stop, now time.Time) {
	l.mu.Lock()
	l.stop, l.stopAt, l.stopFail = s, now, false
	l.mu.Unlock()
}

// Budget outcomes of ApplyBudget.
const (
	BudgetBelow   = "below"   // cost is under the stop ratio
	BudgetStopped = "stopped" // this notice started the stop
	BudgetAlready = "already" // the stop was active already
	BudgetResumed = "resumed" // over the ratio, but an operator resumed this month
	BudgetOld     = "old"     // a notice of a past budget month
	BudgetNoValue = "no_amount"
)

// ApplyBudget records a budget notification. When cost / budget is at
// least ratio, it starts the stop until the end of the budget month,
// unless an operator resumed in this budget month.
func (l *Ledger) ApplyBudget(ctx context.Context, n Notification, ratio float64, now time.Time) (string, Stop, error) {
	if n.BudgetAmount <= 0 {
		return BudgetNoValue, Stop{}, nil
	}
	until := n.IntervalEnd()
	if !until.IsZero() && !now.Before(until) {
		return BudgetOld, Stop{}, nil
	}
	var out string
	var st Stop
	err := provider.UpdateState(ctx, l.Store, l.StopKey(), func(b []byte) ([]byte, error) {
		s := decodeStop(b)
		if s.Stopped && !s.Active(now) {
			s.Stopped, s.Reason = false, "" // the budget month of the old stop ended
		}
		s.LastNotice, s.CostAmount, s.BudgetAmount, s.Currency = now.UTC(), n.CostAmount, n.BudgetAmount, n.CurrencyCode
		switch {
		case n.CostAmount/n.BudgetAmount < ratio:
			out = BudgetBelow
		case s.Active(now):
			out = BudgetAlready
		case now.Before(s.ResumedUntil):
			out = BudgetResumed
		default:
			out = BudgetStopped
			s.Stopped, s.Since, s.Until = true, now.UTC(), until
			s.Reason = fmt.Sprintf("the cloud budget %q is at %.0f%% (%.2f of %.2f %s); the stop percent is %.0f%%",
				n.BudgetDisplayName, 100*n.CostAmount/n.BudgetAmount, n.CostAmount, n.BudgetAmount, n.CurrencyCode, 100*ratio)
		}
		st = s
		return json.Marshal(s)
	})
	if err != nil {
		return "", Stop{}, err
	}
	l.setStopCache(st, now)
	return out, st, nil
}

// ErrNotStopped tells that Resume found no active stop.
var ErrNotStopped = errors.New("spend: the budget stop is not active")

// Resume ends an active budget stop. The budget does not stop new jobs
// again until the end of that budget month. The controller-side limits
// stay: change their settings to allow more spend.
func (l *Ledger) Resume(ctx context.Context, who string, now time.Time) (Stop, error) {
	var st Stop
	err := provider.UpdateState(ctx, l.Store, l.StopKey(), func(b []byte) ([]byte, error) {
		s := decodeStop(b)
		if !s.Active(now) {
			return nil, ErrNotStopped
		}
		s.ResumedUntil = s.Until
		if s.ResumedUntil.IsZero() {
			s.ResumedUntil = MonthEnd(now)
		}
		s.Stopped, s.ResumedAt, s.ResumedBy = false, now.UTC(), who
		st = s
		return json.Marshal(s)
	})
	if err != nil {
		return Stop{}, err
	}
	l.setStopCache(st, now)
	return st, nil
}

// MonthEnd returns the start of the next UTC month.
func MonthEnd(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// DayEnd returns the start of the next UTC day.
func DayEnd(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
}
