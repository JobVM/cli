// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package cachehealth makes the cache report (docs/cache-health.md): for
// each repository and cache key family, the hit rate, the bytes, the
// restore and upload times, the key churn, and findings with a concrete
// fix and the expected minutes saved.
//
// The input is the cache.op events of the keyless cache (the controller
// and the cache server on the VM write them) and the job.timeline events
// (the job time). The minutes come from measured times only:
//
//   - the miss cost: the p50 job time of the jobs with a cache miss minus
//     the p50 job time of the jobs with an exact hit, for the same
//     workflow and job name (the hit jobs include the restore);
//   - the restore time and the upload time: the cache server measures
//     them (cache.op restored and uploaded).
//
// A finding without these data says so (Basis). The package only
// reports. It does no I/O.
package cachehealth

import (
	"cmp"
	"fmt"
	"github.com/jobvm/cli/internal/compact"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/quantile"
	"github.com/jobvm/cli/internal/span30"
)

// The rules. They are constants so that the CLI and the console give the
// same report.
const (
	// MinSaves is the number of saves that the save findings need.
	MinSaves = 3
	// ChurnRatio: a family with this share of new keys per save (or more)
	// and an exact hit rate under ChurnHitRate has key churn.
	ChurnRatio   = 0.8
	ChurnHitRate = 0.5
	// MinDuplicateKeys is the number of keys with the same size and
	// version that make a duplicate finding.
	MinDuplicateKeys = 3
	// MaxListedKeys is the most keys that a finding lists.
	MaxListedKeys = 50
	// MinEvents and MinDays are the cache events of a family, and the UTC
	// days with one, that a saving needs. With less, it is "not enough data
	// yet".
	MinEvents = 5
	MinDays   = 2
	// MinSlowHits is the number of hits that the slow restore finding
	// needs.
	MinSlowHits = 3
)

// Finding kinds.
const (
	KindKeyChurn      = "key_churn"
	KindNoRestoreKeys = "no_restore_keys"
	KindSlowRestore   = "slow_restore"
	KindSaveUnchanged = "save_unchanged"
	KindNeverHit      = "never_hit"
	KindDuplicate     = "duplicate_content"
	KindSaveRefused   = "save_refused"
)

// Basis tells where the minutes of a finding come from.
const (
	// BasisMeasured: measured job, restore or upload times.
	BasisMeasured = "measured"
	// BasisUpperBound: measured times, but the fix can give less (for
	// example a partial hit restores an older entry).
	BasisUpperBound = "upper_bound"
	// BasisNoData: the times are not known (no job.timeline events, or
	// too few jobs, or a cache server without the time report).
	BasisNoData = "no_data"
)

// Op is one cache.op event.
type Op struct {
	Time        time.Time
	Reason      string
	Repo, VM    string
	JobID       string // the job that ran the cache operation; "" for an older release
	Why         string
	Key         string
	Version     string
	MatchedKey  string
	Exact       bool
	RestoreKeys int
	Size        int64 // the entry size (lookup hit, save)
	Bytes, MS   int64 // the measurement (restored, uploaded)
}

func num(v any) int64 {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0
		}
		if n >= float64(math.MaxInt64) {
			return math.MaxInt64
		}
		if n <= float64(math.MinInt64) {
			return math.MinInt64
		}
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

// OpDetails are the details of cache.op that FromRecord uses. A reader of the
// events needs no others.
var OpDetails = []string{"why", "key", "version", "matched_key", "exact", "restore_keys", "size", "bytes", "ms"}

// FromRecord reads an Op. ok is false for another event.
func FromRecord(r events.Record) (Op, bool) {
	if r.Event != string(events.CacheOp) {
		return Op{}, false
	}
	str := func(k string) string { s, _ := r.Details[k].(string); return s }
	exact, _ := r.Details["exact"].(bool)
	return Op{Time: r.Time, Reason: r.Reason, Repo: r.Repo, VM: r.VM, JobID: r.JobID, Why: str("why"), Key: str("key"), Version: str("version"),
		MatchedKey: str("matched_key"), Exact: exact, RestoreKeys: int(num(r.Details["restore_keys"])),
		Size: num(r.Details["size"]), Bytes: num(r.Details["bytes"]), MS: num(r.Details["ms"])}, true
}

// volatile tells if a key segment changes from run to run: a hash (7 or
// more hex characters with a digit) or a long number (a run ID).
func volatile(seg string) bool {
	if len(seg) < 6 {
		return false
	}
	digit, hex := false, true
	for _, c := range seg {
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			hex = false
		}
	}
	if !hex || !digit {
		return false
	}
	return len(seg) >= 7 || strings.Trim(seg, "0123456789") == ""
}

// Family is the key with its first volatile segment and the rest cut to
// "*". Keys of one family are the same cache at different contents.
// A key without a volatile segment is its own family.
func Family(key string) string {
	start := 0
	for i := 0; i <= len(key); i++ {
		if i < len(key) && !strings.ContainsRune("-_/.:", rune(key[i])) {
			continue
		}
		if volatile(key[start:i]) {
			return key[:start] + "*"
		}
		start = i + 1
	}
	return key
}

// Group is the report of one repository and key family.
type Group struct {
	Repo   string `json:"repo"`
	Family string `json:"family"`
	// Lookups = Hits (exact) + Partial + Misses.
	Lookups int     `json:"lookups"`
	Hits    int     `json:"hits"`
	Partial int     `json:"partial_hits"`
	Misses  int     `json:"misses"`
	HitRate float64 `json:"hit_rate"` // (Hits + Partial) / Lookups
	// Saves and the distinct saved keys. KeyChurn = KeysSaved / Saves.
	Saves     int     `json:"saves"`
	KeysSaved int     `json:"keys_saved"`
	KeyChurn  float64 `json:"key_churn"`
	// BytesRestored is the sum of the hit sizes; BytesSaved of the saves.
	BytesRestored int64 `json:"bytes_restored"`
	BytesSaved    int64 `json:"bytes_saved"`
	// RestoreP50MS and UploadP50MS: the times that the cache server
	// measured. 0: not known.
	RestoreP50MS int64 `json:"restore_p50_ms"`
	UploadP50MS  int64 `json:"upload_p50_ms"`
	// MissCostMS: how much longer a job with a miss takes than a job with
	// an exact hit at the same time (Compare, same workflow job). 0 with
	// MissCostKnown false: too few jobs. MissCostMaxMS is the upper limit
	// (Comparison.MaxMS), and MissCostJobs the compared misses.
	MissCostMS    int64 `json:"miss_cost_ms"`
	MissCostMaxMS int64 `json:"miss_cost_max_ms,omitempty"`
	MissCostJobs  int   `json:"miss_cost_jobs,omitempty"`
	MissCostKnown bool  `json:"miss_cost_known"`
	// MissesNoRestoreKeys: misses of lookups without restore keys.
	MissesNoRestoreKeys int `json:"misses_no_restore_keys"`
	// SavesUnchanged: saves with the same size as the save before.
	SavesUnchanged int `json:"saves_unchanged"`
	// RefusedSaves: saves that the write ref of the VM refused.
	RefusedSaves int `json:"refused_saves"`
	// Days are the UTC days with a lookup, the oldest first. Their sums are
	// the counts of the group.
	Days []DayCount `json:"-"`
}

// DayCount has the lookups of one UTC day.
type DayCount struct {
	Day                            string // 2026-12-23
	Lookups, Hits, Partial, Misses int
}

// day is the count of the day of t. AnalyzeOps calls it in time order.
func (g *Group) day(t time.Time) *DayCount {
	d := t.UTC().Format(time.DateOnly)
	if n := len(g.Days); n == 0 || g.Days[n-1].Day != d {
		g.Days = append(g.Days, DayCount{Day: d})
	}
	c := &g.Days[len(g.Days)-1]
	c.Lookups++
	return c
}

// Finding is one problem with a fix.
type Finding struct {
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Family string `json:"family"`
	Detail string `json:"detail"`
	Fix    string `json:"fix"`
	// MinutesSaved is the expected job time saved in the period.
	MinutesSaved float64 `json:"minutes_saved"`
	// Minutes30d is MinutesSaved for 30 days (internal/span30).
	Minutes30d float64 `json:"minutes_30d"`
	Basis      string  `json:"basis"`
	// DataDays are the days of data that Minutes30d comes from
	// (Span.Days).
	DataDays float64     `json:"data_days,omitempty"`
	FewRuns  bool        `json:"few_runs,omitempty"` // DataDays are of the install (Span.Few)
	Span     span30.Span `json:"-"`
	// Keys (duplicate_content) are the keys with the same content, at most
	// MaxListedKeys. KeyCount is the count of all of them.
	Keys     []string `json:"keys,omitempty"`
	KeyCount int      `json:"key_count,omitempty"`
	// PartlyKnown: Basis is no_data, but a part of the minutes is known,
	// so the saving is at least this value.
	PartlyKnown bool `json:"partly_known,omitempty"`
	// Events and EventDays are the cache events of the family and the UTC
	// days with one (duplicate_content: of the repository). NotEnough: "not
	// enough data yet". Then there is no saving.
	Events    int  `json:"events,omitempty"`
	EventDays int  `json:"event_days,omitempty"`
	NotEnough bool `json:"not_enough_data,omitempty"`
	// Marker is the change marker whose earlier data does not count, in words.
	Marker string `json:"marker,omitempty"`
	// NoGain (slow_restore): the jobs with a hit were not faster.
	NoGain bool `json:"no_gain,omitempty"`
}

// Report is the cache report of one period.
type Report struct {
	Period time.Duration `json:"period_ns"`
	Ops    int           `json:"ops"`
	Jobs   int           `json:"jobs"` // job.timeline events used
	// Families, Lookups and Found are of all groups: Groups can be cut. Found
	// are the lookups with an exact or a partial hit.
	Families int       `json:"families"`
	Lookups  int       `json:"lookups"`
	Found    int       `json:"found"`
	Groups   []Group   `json:"groups"`
	Findings []Finding `json:"findings"`
	// MinutesSaved: for each group the largest finding (the findings of
	// one group overlap), plus the duplicate findings.
	MinutesSaved float64 `json:"minutes_saved"`
	// Minutes30d is the same sum of Finding.Minutes30d. DataDays are the
	// days of data of the findings with a saving, or of all families when
	// there is no saving. When they are different, it is the largest, and
	// DataDaysMin is the smallest. Note is a sentence for less than a week
	// of data.
	Minutes30d  float64 `json:"minutes_30d"`
	DataDays    float64 `json:"data_days"`
	DataDaysMin float64 `json:"data_days_min,omitempty"`
	Note        string  `json:"data_note,omitempty"`
	// FewRuns is the count of these values with less than 10 cache events.
	FewRuns int `json:"few_runs,omitempty"`
	// DataText is the source of the total: "from 5 days of data".
	DataText string `json:"data_text,omitempty"`
	// PartlyKnown: a finding has a saving that is only partly known. The
	// total is then not always the least value: see AtLeast.
	PartlyKnown bool `json:"partly_known,omitempty"`
}

// FoundRate is the share of the lookups that found a cache, 0 to 1.
func (r Report) FoundRate() float64 {
	if r.Lookups == 0 {
		return 0
	}
	return float64(r.Found) / float64(r.Lookups)
}

// DaysText is DataText.
func (r Report) DaysText() string { return r.DataText }

type jobKey struct{ repo, workflow, job string }

type groupData struct {
	g          Group
	keys       map[string]bool
	restoreMS  []int64
	uploadMS   []int64
	vmHit      map[int32]bool // the number of a unit (Op.unit) -> exact hit (true) or miss (false)
	hasEntries bool
	// The size and the version of the last save.
	lastSize    int64
	lastVersion string
}

// unitJob is the job of a unit; ok: its job time counts.
type unitJob struct {
	job jobKey
	Sample
	ok bool
}

// lookup keeps the first exact hit or miss of a unit.
func (gd *groupData) lookup(unit int32, hit bool) {
	if _, seen := gd.vmHit[unit]; !seen {
		gd.vmHit[unit] = hit
	}
}

// unit is the job of an Op for the miss cost: "job ID" when the event
// has the job ID, else the VM name (an older release). After a swap, the
// cache.op events name the job that runs on the VM (jobvm-cache-job), so
// the two jobs of one VM count apart.
func (o Op) unit() string {
	if o.JobID != "" {
		return "job " + o.JobID
	}
	return o.VM
}

func p50(v []int64) int64 { return quantile.Of(v, 0.5) }

// NoSaving tells that the times are known and the saving is 0, for example
// because the jobs with a miss were not slower.
func (f Finding) NoSaving() bool { return f.Basis != BasisNoData && f.Minutes30d == 0 && !f.NotEnough }

// NoSaving tells that a finding has a measured saving and the total is 0.
func (r Report) NoSaving() bool {
	return r.Minutes30d == 0 && slices.ContainsFunc(r.Findings, Finding.NoSaving)
}

// SomeNotMeasured tells that a finding has no known saving.
func (r Report) SomeNotMeasured() bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.NotEnough || f.Basis == BasisNoData && !f.PartlyKnown })
}

// MinutesText is a number of minutes with one decimal. A small value is not
// "0.0".
func MinutesText(m float64) string {
	if m > 0 && m < 0.05 {
		return "under 0.1"
	}
	return fmt.Sprintf("%.1f", m)
}

// AtLeast tells that the total is the least saving: a finding is only partly
// known, and no "at most" value is in the report.
func (r Report) AtLeast() bool {
	return r.PartlyKnown && !slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Basis == BasisUpperBound && f.Minutes30d > 0 })
}

// NotMeasured tells that no finding has a known saving, so the total is
// not 0 but not known. false: no finding.
func (r Report) NotMeasured() bool {
	return len(r.Findings) > 0 && !slices.ContainsFunc(r.Findings, func(f Finding) bool { return !f.NotEnough && (f.Basis != BasisNoData || f.PartlyKnown) })
}

// size is a readable size: "210 MB".
func size(b int64) string {
	// The limits are of the rounded value: 999,999,999 bytes are 1 GB.
	switch {
	case b >= 999_500_000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(b)/1e9), ".0") + " GB"
	case b >= 999_500:
		return fmt.Sprintf("%.0f MB", float64(b)/1e6)
	case b >= 1000:
		return fmt.Sprintf("%.0f kB", float64(b)/1e3)
	}
	return plural.N(int(b), "byte", "bytes")
}

func sec(ms int64) string { return fmt.Sprintf("%.0f s", float64(ms)/1000) }

func gib(b int64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
}

// VMJob is the part of a job.timeline record that Analyze reads: the VM
// of a job, the job key and the job time.
type VMJob struct {
	VM, Repo, Workflow, JobName string
	JobID                       string // "" when the record has none
	MS                          int64
	Ended                       time.Time
	// Failed: the job did not succeed. Its job time does not count in the
	// miss cost.
	Failed bool
}

// detailConclusion is the details key of job.timeline with the conclusion.
const detailConclusion = "conclusion"

// JobDetails are the details of job.timeline that VMJobOf uses. A reader
// of the events needs no others.
var JobDetails = []string{jobend.DetailPhases, detailConclusion}

// VMJobOf reads a VMJob from a job.timeline record. ok is false for
// another event, a record without a VM, or a job time of 0.
func VMJobOf(r events.Record) (VMJob, bool) {
	if r.Event != string(events.JobTimeline) || r.VM == "" {
		return VMJob{}, false
	}
	ms, ok := jobend.PhasesOf(r)[jobend.PhaseJob]
	if !ok || ms <= 0 {
		return VMJob{}, false
	}
	c, _ := r.Details[detailConclusion].(string)
	return VMJob{VM: r.VM, JobID: r.JobID, Repo: r.Repo, Workflow: r.Workflow, JobName: r.JobName, MS: ms,
		Ended: r.Time, Failed: c != "" && c != "success"}, true
}

// Start gives the change marker of a repository (AnalyzeOps).
type Start func(repo string) (at time.Time, text func(n int) string)

// Analyze makes the report from cache.op and job.timeline records.
// Other records are ignored. w is the window of the read of cache.op.
// Each key family has its own days of data: from its first cache.op.
func Analyze(rs []events.Record, w span30.Window) Report {
	var ops Ops
	var jobs VMJobs
	for _, r := range rs {
		if j, ok := VMJobOf(r); ok {
			jobs.Append(j)
		} else if o, ok := FromRecord(r); ok {
			ops.Append(o)
		}
	}
	return AnalyzeOps(ops, jobs, w, nil)
}

// Ops and VMJobs keep many values in little memory (internal/compact).
type (
	Ops    = compact.List[Op]
	VMJobs = compact.List[VMJob]
)

// AnalyzeOps makes the report from the cache operations (FromRecord)
// and the VM jobs (VMJobOf) of the records. A caller that keeps these
// small values, and not the records, uses it (the optimizer). An Op
// without a key does not count. The order of each list is the order of
// the records. AnalyzeOps sorts the indexes of ops.
//
// start is the change marker of a repository (internal/markers): only the
// cache events at or after the time count, and text is the evidence for n jobs.
// The families are not of one job, so only a marker of the repository or of the
// install is for them. Nil, or the zero time: the full window.
func AnalyzeOps(in Ops, jobs VMJobs, w span30.Window, start Start) Report {
	rep := Report{Period: w.Until.Sub(w.Since)}
	groups := map[string]*groupData{}
	get := func(repo, key string) *groupData {
		f := Family(key)
		id := repo + "\x00" + f
		gd := groups[id]
		if gd == nil {
			gd = &groupData{g: Group{Repo: repo, Family: f}, keys: map[string]bool{}, vmHit: map[int32]bool{}}
			groups[id] = gd
		}
		return gd
	}
	unitOf := map[string]int32{} // unit (Op.unit) -> its number
	var jobAt []unitJob          // the job of each unit
	type sizeKey struct {
		repo, version string
		size          int64
	}
	sameSize := map[sizeKey]map[string]bool{}
	sizeUpload := map[sizeKey][]int64{}
	starts := map[string]repoStart{}
	startOf := func(repo string) repoStart {
		st, ok := starts[repo]
		if !ok && start != nil {
			if st.at, st.text = start(repo); !st.at.After(w.Since) {
				st = repoStart{}
			}
			starts[repo] = st
		}
		return st
	}
	type opAt struct{ at, i int64 }
	var order []opAt
	for i := range in.Len() {
		if o := in.At(i); o.Key != "" && !o.Time.Before(startOf(o.Repo).at) {
			order = append(order, opAt{o.Time.UnixNano(), int64(i)})
		}
	}
	slices.SortFunc(order, func(a, b opAt) int { return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.i, b.i)) })
	sorted := make([]int32, len(order))
	for i, o := range order {
		sorted[i] = int32(o.i)
	}
	ops := in.Pick(sorted)
	order, sorted = nil, nil
	rep.Ops = ops.Len()
	// The span of each key family. An entry of a duplicate lives until the
	// next change of the content, so a duplicate has the span of the
	// repository.
	type family struct{ repo, name string }
	times := map[family][]time.Time{}
	var allTimes []time.Time
	for o := range ops.All() {
		allTimes = append(allTimes, o.Time)
		k := family{o.Repo, Family(o.Key)}
		times[k] = append(times[k], o.Time)
	}
	spans, repoTimes, repoSpans := map[family]span30.Span{}, map[string][]time.Time{}, map[string]span30.Span{}
	reads := map[time.Time]span30.Span{}
	readOf := func(from time.Time) span30.Span {
		sp, ok := reads[from]
		if !ok {
			sp = w.Start(from).Of(span30.Times(allTimes))
			reads[from] = sp
		}
		return sp
	}
	for k, ts := range times {
		from := startOf(k.repo).at
		s := w.Start(from).Group(readOf(from), span30.Times(ts))
		spans[k] = s
		for _, t := range ts {
			if s.Has(t) {
				repoTimes[k.repo] = append(repoTimes[k.repo], t)
			}
		}
	}
	for repo, ts := range repoTimes {
		from := startOf(repo).at
		repoSpans[repo] = w.Start(from).Group(readOf(from), span30.Times(ts))
	}
	ops = ops.Filter(func(o Op) bool { return spans[family{o.Repo, Family(o.Key)}].Has(o.Time) })
	var saved, all span30.Range
	repoJobs := map[string]map[string]bool{}
	for o := range ops.All() {
		if u := o.unit(); events.Reason(o.Reason) == events.RestoreHit || events.Reason(o.Reason) == events.RestoreMiss {
			if _, ok := unitOf[u]; !ok {
				unitOf[u] = int32(len(unitOf))
			}
		}
		if startOf(o.Repo).text != nil {
			if repoJobs[o.Repo] == nil {
				repoJobs[o.Repo] = map[string]bool{}
			}
			repoJobs[o.Repo][o.unit()] = true
		}
	}
	jobAt = make([]unitJob, len(unitOf))
	for j := range jobs.All() {
		// The job ID, and the VM for an Op without a job ID (an older
		// release). After a swap, one VM runs two jobs: only the job ID
		// keeps them apart.
		units := []string{j.VM}
		if j.JobID != "" {
			units = append(units, "job "+j.JobID)
		}
		for _, u := range units {
			if n, ok := unitOf[u]; ok {
				jobAt[n] = unitJob{jobKey{j.Repo, j.Workflow, j.JobName}, Sample{Ended: j.Ended, MS: j.MS}, !j.Failed}
			}
		}
		rep.Jobs++
	}
	scaled := func(f *Finding, s span30.Span, ts []time.Time) {
		f.Events, f.EventDays = len(ts), eventDays(ts)
		if text := startOf(f.Repo).text; text != nil {
			f.Marker = text(len(repoJobs[f.Repo]))
		}
		// A refused save is a fault and has no saving: the first one counts.
		if f.Kind != KindSaveRefused && (f.Events < MinEvents || f.EventDays > 0 && f.EventDays < MinDays) {
			f.NotEnough, f.MinutesSaved = true, 0
		}
		f.Span, f.DataDays, f.FewRuns, f.Minutes30d = s, s.Days(), s.Few(), f.MinutesSaved*s.Scale()
		f.PartlyKnown = optimizewire.PartlyKnown(f.Basis, 0, f.Minutes30d)
		rep.PartlyKnown = rep.PartlyKnown || f.PartlyKnown
		if f.MinutesSaved > 0 {
			saved.Add(s)
		}
	}
	for o := range ops.All() {
		gd := get(o.Repo, o.Key)
		g := &gd.g
		switch events.Reason(o.Reason) {
		case events.RestoreHit:
			g.Lookups++
			day := g.day(o.Time)
			g.BytesRestored += o.Size
			gd.hasEntries = true
			if o.Exact {
				g.Hits++
				day.Hits++
				gd.lookup(unitOf[o.unit()], true)
			} else {
				g.Partial++
				day.Partial++
			}
		case events.RestoreMiss:
			g.Lookups++
			g.Misses++
			g.day(o.Time).Misses++
			if o.RestoreKeys == 0 {
				g.MissesNoRestoreKeys++
			}
			gd.lookup(unitOf[o.unit()], false)
		case events.Save:
			g.Saves++
			g.BytesSaved += o.Size
			gd.keys[o.Key] = true
			gd.hasEntries = true
			if g.Saves > 1 && o.Size > 0 && gd.lastSize == o.Size && gd.lastVersion == o.Version {
				g.SavesUnchanged++
			}
			gd.lastSize, gd.lastVersion = o.Size, o.Version
			if o.Size > 0 {
				sk := sizeKey{o.Repo, o.Version, o.Size}
				if sameSize[sk] == nil {
					sameSize[sk] = map[string]bool{}
				}
				sameSize[sk][o.Key] = true
			}
		case events.Restored:
			gd.restoreMS = append(gd.restoreMS, o.MS)
		case events.Uploaded:
			gd.uploadMS = append(gd.uploadMS, o.MS)
			sk := sizeKey{o.Repo, o.Version, o.Bytes}
			sizeUpload[sk] = append(sizeUpload[sk], o.MS)
		case events.Denied:
			if o.Why == "write_ref" {
				g.RefusedSaves++
			}
		}
	}

	var keys []string
	for k := range groups {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		gd := groups[k]
		g := &gd.g
		if g.Lookups > 0 {
			g.HitRate = float64(g.Hits+g.Partial) / float64(g.Lookups)
		}
		g.KeysSaved = len(gd.keys)
		if g.Saves > 0 {
			g.KeyChurn = float64(g.KeysSaved) / float64(g.Saves)
		}
		g.RestoreP50MS, g.UploadP50MS = p50(gd.restoreMS), p50(gd.uploadMS)
		if c, ok := missCost(gd.vmHit, jobAt); ok {
			g.MissCostMS, g.MissCostMaxMS, g.MissCostJobs, g.MissCostKnown = c.CostMS, c.MaxMS, c.Misses, true
		}
		fs := findings(gd)
		span := spans[family{g.Repo, g.Family}]
		all.Add(span)
		best := 0.0
		for i := range fs {
			scaled(&fs[i], span, times[family{g.Repo, g.Family}])
			best = max(best, fs[i].MinutesSaved)
		}
		rep.MinutesSaved += best
		rep.Minutes30d += best * span.Scale()
		rep.Findings = append(rep.Findings, fs...)
		rep.Groups = append(rep.Groups, *g)
		rep.Families++
		rep.Lookups += g.Lookups
		rep.Found += g.Hits + g.Partial
	}

	// Duplicate content: one size and version under several keys.
	var sks []sizeKey
	for sk, ks := range sameSize {
		// BuildKit makes the keys of its layers: nobody can change them.
		for k := range ks {
			if strings.HasPrefix(k, "buildkit-blob-") {
				delete(ks, k)
			}
		}
		if len(ks) >= MinDuplicateKeys {
			sks = append(sks, sk)
		}
	}
	slices.SortFunc(sks, func(a, b sizeKey) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(b.size, a.size), cmp.Compare(a.version, b.version))
	})
	for _, sk := range sks {
		var names []string
		for n := range sameSize[sk] {
			names = append(names, n)
		}
		slices.Sort(names)
		f := Finding{Kind: KindDuplicate, Repo: sk.repo, Family: Family(names[0]),
			Detail: fmt.Sprintf("%d keys hold an entry of the same size (%s) and version: %s, and %d more with the same size. The content is very likely the same.",
				len(names), size(sk.size), names[0], len(names)-1),
			Keys: names[:min(len(names), MaxListedKeys)], KeyCount: len(names),
			Fix:   "Use one key for the shared content: leave the job name or the matrix value out of the key, and let all jobs restore it. Save it from one job.",
			Basis: BasisNoData}
		if up := sizeUpload[sk]; len(up) > 0 {
			f.MinutesSaved = float64(int64(len(names)-1)*p50(up)) / 60000
			f.Basis = BasisMeasured
		}
		scaled(&f, repoSpans[sk.repo], repoTimes[sk.repo])
		rep.MinutesSaved += f.MinutesSaved
		rep.Minutes30d += f.Minutes30d
		rep.Findings = append(rep.Findings, f)
	}
	if rep.MinutesSaved == 0 {
		saved = all
	}
	rep.Note = saved.Note()
	rep.DataText, rep.FewRuns = saved.Text(), saved.Few()
	rep.DataDaysMin, rep.DataDays = saved.Days()

	slices.SortStableFunc(rep.Groups, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Lookups+b.Saves, a.Lookups+a.Saves), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Family, b.Family))
	})
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(b.Minutes30d, a.Minutes30d), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind))
	})
	return rep
}

type repoStart struct {
	at   time.Time
	text func(int) string
}

// eventDays counts the UTC days; 0: a time is not known.
func eventDays(ts []time.Time) int {
	days := map[string]bool{}
	for _, t := range ts {
		if t.IsZero() {
			return 0
		}
		days[t.UTC().Format(time.DateOnly)] = true
	}
	return len(days)
}

// missCost compares the miss jobs with the exact hit jobs for each
// workflow job (Compare). The cost is the p50 of the workflow jobs, and
// the upper limit is the largest one.
func missCost(vmHit map[int32]bool, jobAt []unitJob) (Comparison, bool) {
	samples := map[jobKey][]Sample{}
	for u, h := range vmHit {
		if j := jobAt[u]; j.ok {
			j.Hit = h
			samples[j.job] = append(samples[j.job], j.Sample)
		}
	}
	var costs []int64
	out := Comparison{MaxMS: math.MinInt64}
	for _, ss := range samples {
		if c, ok := Compare(ss); ok {
			costs = append(costs, c.CostMS)
			out.MaxMS = max(out.MaxMS, c.MaxMS)
			out.Misses += c.Misses
			out.Samples += c.Samples
		}
	}
	if len(costs) == 0 {
		return Comparison{}, false
	}
	out.CostMS = p50(costs)
	return out, true
}

// findings makes the findings of one group.
func findings(gd *groupData) []Finding {
	g := gd.g
	var out []Finding
	add := func(kind, detail, fix string, seconds float64, basis string) {
		out = append(out, Finding{Kind: kind, Repo: g.Repo, Family: g.Family, Detail: detail, Fix: fix,
			MinutesSaved: max(0, seconds) / 60, Basis: basis})
	}
	cost := float64(g.MissCostMS) / 1000
	upload := float64(g.UploadP50MS) / 1000
	restore := float64(g.RestoreP50MS) / 1000
	costBasis := func(b string) string {
		if !g.MissCostKnown {
			return BasisNoData
		}
		return b
	}
	costText := "no job time data"
	if g.MissCostKnown {
		costText = "a miss costs " + sec(g.MissCostMS) + " of job time"
		if g.MissCostMS <= 0 {
			costText = "the jobs with a miss were not slower"
		}
	}

	if g.RefusedSaves > 0 {
		add(KindSaveRefused,
			fmt.Sprintf("The write ref of the VM refused %s: the runtime token of the job was for another ref.", plural.N(g.RefusedSaves, "save", "saves")),
			"Use a controller of this release or later: it moves the write ref of a VM to the job that runs on it (a runner swap). A refusal after that is a job that sent the token of another ref; check the job.",
			0, BasisNoData)
	}

	if g.Saves >= MinSaves && g.KeyChurn >= ChurnRatio && g.Lookups > 0 && float64(g.Hits)/float64(g.Lookups) < ChurnHitRate {
		extra := float64(max(0, g.Saves-1)) * upload
		secs := extra
		if g.MissCostKnown {
			secs += float64(g.Misses) * cost
		}
		basis := BasisMeasured
		if !g.MissCostKnown || g.UploadP50MS == 0 {
			basis = BasisNoData
		}
		add(KindKeyChurn,
			fmt.Sprintf("%d saves made %s, and %d of %s had no exact hit (%s). The key changes on almost every run.",
				g.Saves, plural.N(g.KeysSaved, "new key", "new keys"), g.Lookups-g.Hits, plural.N(g.Lookups, "lookup", "lookups"), costText),
			"Build the key from the lock file of the project (go.sum, package-lock.json, Cargo.lock), for example key: NAME-${{ runner.os }}-${{ hashFiles('**/go.sum') }}. Do not put github.sha, github.run_id or a date in the key.",
			secs, basis)
	}

	if g.MissesNoRestoreKeys > 0 && gd.hasEntries {
		prefix := strings.TrimSuffix(g.Family, "*")
		if prefix == g.Family {
			prefix = g.Family + "-"
		}
		add(KindNoRestoreKeys,
			fmt.Sprintf("%s without restore-keys missed, although the family has entries (%s).", plural.N(g.MissesNoRestoreKeys, "lookup", "lookups"), costText),
			fmt.Sprintf("Add a fallback: restore-keys: %s. A partial hit restores the newest entry of the family, and the job updates it.", prefix),
			float64(g.MissesNoRestoreKeys)*cost, costBasis(BasisUpperBound))
	}

	if g.Hits+g.Partial >= MinSlowHits && g.MissCostKnown && g.RestoreP50MS >= max(MinSlowRestoreMS, g.MissCostMaxMS) {
		hits := float64(g.Hits + g.Partial)
		avg := int64(0)
		if hits > 0 {
			avg = g.BytesRestored / int64(hits)
		}
		if g.MissCostMaxMS <= 0 {
			add(KindSlowRestore,
				fmt.Sprintf("A hit restores %s in %s, but the jobs with a hit were not faster than the jobs with a miss at the same time (%s compared).", gib(avg), sec(g.RestoreP50MS), plural.N(g.MissCostJobs, "miss", "misses")),
				"Run the job some times without this cache step. When the job is not slower, remove the step, or cache only the download store (for example the pnpm store or ~/.cache/pip) and not the installed tree. For Docker layers use a sticky disk (sticky=docker).",
				hits*restore+float64(g.Saves)*upload, BasisUpperBound)
			out[len(out)-1].NoGain = true
		} else {
			add(KindSlowRestore,
				fmt.Sprintf("A hit restores %s in %s and saves at most %s of job time net (%s compared).", gib(avg), sec(g.RestoreP50MS), sec(g.MissCostMaxMS), plural.N(g.MissCostJobs, "miss", "misses")),
				"Narrow the paths to the files that the job reads, or put the cache on a sticky disk (sticky=NAME): a disk from the image needs no restore in the job.",
				hits*restore, BasisUpperBound)
		}
	}

	if g.SavesUnchanged > 0 && g.Saves >= MinSaves {
		basis := BasisMeasured
		if g.UploadP50MS == 0 {
			basis = BasisNoData
		}
		add(KindSaveUnchanged,
			fmt.Sprintf("%d of %d saves uploaded an entry of the same size as the save before: very likely no change.", g.SavesUnchanged, g.Saves),
			"Use a key that changes only when the content changes (hashFiles of the lock file): an exact hit then skips the save. Or save only on the default branch with actions/cache/save.",
			float64(g.SavesUnchanged)*upload, basis)
	}

	if g.Saves >= MinSaves && g.Hits+g.Partial == 0 && g.Lookups > 0 {
		basis := BasisMeasured
		if g.UploadP50MS == 0 {
			basis = BasisNoData
		}
		add(KindNeverHit,
			fmt.Sprintf("%d saves and %s, and no hit.", g.Saves, plural.N(g.Lookups, "lookup", "lookups")),
			"Check that the save and the restore use the same paths and OS (the version changes with them) and a key that a later run can find. If no run can use the entry, remove the cache step.",
			float64(g.Saves)*upload, basis)
	}
	return out
}
