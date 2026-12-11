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
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/internal/quantile"
)

// The rules. They are constants so that the CLI and the console give the
// same report.
const (
	// MinJobs is the number of hit jobs and of miss jobs of one workflow
	// job that the miss cost needs.
	MinJobs = 2
	// MinSaves is the number of saves that the save findings need.
	MinSaves = 3
	// ChurnRatio: a family with this share of new keys per save (or more)
	// and an exact hit rate under ChurnHitRate has key churn.
	ChurnRatio   = 0.8
	ChurnHitRate = 0.5
	// MinDuplicateKeys is the number of keys with the same size and
	// version that make a duplicate finding.
	MinDuplicateKeys = 3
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
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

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
	// an exact hit (p50, same workflow job). 0 with MissCostKnown false:
	// too few jobs.
	MissCostMS    int64 `json:"miss_cost_ms"`
	MissCostKnown bool  `json:"miss_cost_known"`
	// MissesNoRestoreKeys: misses of lookups without restore keys.
	MissesNoRestoreKeys int `json:"misses_no_restore_keys"`
	// SavesUnchanged: saves with the same size as the save before.
	SavesUnchanged int `json:"saves_unchanged"`
	// RefusedSaves: saves that the write ref of the VM refused.
	RefusedSaves int `json:"refused_saves"`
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
	Basis        string  `json:"basis"`
}

// Report is the cache report of one period.
type Report struct {
	Period   time.Duration `json:"period_ns"`
	Ops      int           `json:"ops"`
	Jobs     int           `json:"jobs"` // job.timeline events used
	Groups   []Group       `json:"groups"`
	Findings []Finding     `json:"findings"`
	// MinutesSaved: for each group the largest finding (the findings of
	// one group overlap), plus the duplicate findings.
	MinutesSaved float64 `json:"minutes_saved"`
}

type jobKey struct{ repo, workflow, job string }

type groupData struct {
	g          Group
	keys       map[string]bool
	restoreMS  []int64
	uploadMS   []int64
	saves      []Op
	vmHit      map[string]bool // unit (Op.unit) -> exact hit (true) or miss (false)
	hasEntries bool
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
}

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
	return VMJob{VM: r.VM, JobID: r.JobID, Repo: r.Repo, Workflow: r.Workflow, JobName: r.JobName, MS: ms}, true
}

// Analyze makes the report from cache.op and job.timeline records.
// Other records are ignored.
func Analyze(rs []events.Record, period time.Duration) Report {
	var ops []Op
	var jobs []VMJob
	for _, r := range rs {
		if j, ok := VMJobOf(r); ok {
			jobs = append(jobs, j)
		} else if o, ok := FromRecord(r); ok {
			ops = append(ops, o)
		}
	}
	return AnalyzeOps(ops, jobs, period)
}

// AnalyzeOps makes the report from the cache operations (FromRecord)
// and the VM jobs (VMJobOf) of the records. A caller that keeps these
// small values, and not the records, uses it (the optimizer). An Op
// without a key does not count. The order of each list is the order of
// the records. AnalyzeOps sorts a copy of ops.
func AnalyzeOps(in []Op, jobs []VMJob, period time.Duration) Report {
	rep := Report{Period: period}
	groups := map[string]*groupData{}
	get := func(repo, key string) *groupData {
		f := Family(key)
		id := repo + "\x00" + f
		gd := groups[id]
		if gd == nil {
			gd = &groupData{g: Group{Repo: repo, Family: f}, keys: map[string]bool{}, vmHit: map[string]bool{}}
			groups[id] = gd
		}
		return gd
	}
	jobOf := map[string]jobKey{} // unit (Op.unit) -> workflow job
	jobMS := map[string]int64{}  // unit -> job time
	type sizeKey struct {
		repo, version string
		size          int64
	}
	sameSize := map[sizeKey]map[string]bool{}
	sizeUpload := map[sizeKey][]int64{}
	for _, j := range jobs {
		// The job ID, and the VM for an Op without a job ID (an older
		// release). After a swap, one VM runs two jobs: only the job ID
		// keeps them apart.
		units := []string{j.VM}
		if j.JobID != "" {
			units = append(units, "job "+j.JobID)
		}
		for _, u := range units {
			jobOf[u] = jobKey{j.Repo, j.Workflow, j.JobName}
			jobMS[u] = j.MS
		}
		rep.Jobs++
	}
	ops := make([]Op, 0, len(in))
	for _, o := range in {
		if o.Key != "" {
			ops = append(ops, o)
		}
	}
	slices.SortStableFunc(ops, func(a, b Op) int { return a.Time.Compare(b.Time) })
	rep.Ops = len(ops)
	for _, o := range ops {
		gd := get(o.Repo, o.Key)
		g := &gd.g
		switch events.Reason(o.Reason) {
		case events.RestoreHit:
			g.Lookups++
			g.BytesRestored += o.Size
			gd.hasEntries = true
			if o.Exact {
				g.Hits++
				if _, seen := gd.vmHit[o.unit()]; !seen {
					gd.vmHit[o.unit()] = true
				}
			} else {
				g.Partial++
			}
		case events.RestoreMiss:
			g.Lookups++
			g.Misses++
			if o.RestoreKeys == 0 {
				g.MissesNoRestoreKeys++
			}
			if _, seen := gd.vmHit[o.unit()]; !seen {
				gd.vmHit[o.unit()] = false
			}
		case events.Save:
			g.Saves++
			g.BytesSaved += o.Size
			gd.keys[o.Key] = true
			gd.hasEntries = true
			if n := len(gd.saves); n > 0 && o.Size > 0 && gd.saves[n-1].Size == o.Size && gd.saves[n-1].Version == o.Version {
				g.SavesUnchanged++
			}
			gd.saves = append(gd.saves, o)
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
		g.MissCostMS, g.MissCostKnown = missCost(gd.vmHit, jobOf, jobMS)
		fs := findings(gd)
		best := 0.0
		for _, f := range fs {
			best = max(best, f.MinutesSaved)
		}
		rep.MinutesSaved += best
		rep.Findings = append(rep.Findings, fs...)
		rep.Groups = append(rep.Groups, *g)
	}

	// Duplicate content: one size and version under several keys.
	var sks []sizeKey
	for sk, ks := range sameSize {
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
			Detail: fmt.Sprintf("%d keys hold an entry of the same size (%d bytes) and version: %s. The content is very likely the same.",
				len(names), sk.size, strings.Join(names[:min(len(names), 4)], ", ")),
			Fix:   "Use one key for the shared content: leave the job name or the matrix value out of the key, and let all jobs restore it. Save it from one job.",
			Basis: BasisNoData}
		if up := sizeUpload[sk]; len(up) > 0 {
			f.MinutesSaved = float64(int64(len(names)-1)*p50(up)) / 60000
			f.Basis = BasisMeasured
		}
		rep.MinutesSaved += f.MinutesSaved
		rep.Findings = append(rep.Findings, f)
	}

	slices.SortStableFunc(rep.Groups, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.Lookups+b.Saves, a.Lookups+a.Saves), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Family, b.Family))
	})
	slices.SortStableFunc(rep.Findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(b.MinutesSaved, a.MinutesSaved), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind))
	})
	return rep
}

// missCost compares the job times of the miss jobs and of the exact hit
// jobs, for each workflow job with MinJobs of each. It returns the p50
// of the differences.
func missCost(vmHit map[string]bool, jobOf map[string]jobKey, jobMS map[string]int64) (int64, bool) {
	hit, miss := map[jobKey][]int64{}, map[jobKey][]int64{}
	for vm, h := range vmHit {
		jk, ok := jobOf[vm]
		if !ok {
			continue
		}
		if h {
			hit[jk] = append(hit[jk], jobMS[vm])
		} else {
			miss[jk] = append(miss[jk], jobMS[vm])
		}
	}
	var diffs []int64
	for jk, hs := range hit {
		if ms := miss[jk]; len(hs) >= MinJobs && len(ms) >= MinJobs {
			diffs = append(diffs, p50(ms)-p50(hs))
		}
	}
	if len(diffs) == 0 {
		return 0, false
	}
	return p50(diffs), true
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
	}

	if g.RefusedSaves > 0 {
		add(KindSaveRefused,
			fmt.Sprintf("The write ref of the VM refused %d saves: the runtime token of the job was for another ref.", g.RefusedSaves),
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
			fmt.Sprintf("%d saves made %d new keys, and %d of %d lookups had no exact hit (%s). The key changes on almost every run.",
				g.Saves, g.KeysSaved, g.Lookups-g.Hits, g.Lookups, costText),
			"Build the key from the lock file, for example key: NAME-${{ runner.os }}-${{ hashFiles('**/package-lock.json') }}. Do not put github.sha, github.run_id or a date in the key.",
			secs, basis)
	}

	if g.MissesNoRestoreKeys > 0 && gd.hasEntries {
		prefix := strings.TrimSuffix(g.Family, "*")
		if prefix == g.Family {
			prefix = g.Family + "-"
		}
		add(KindNoRestoreKeys,
			fmt.Sprintf("%d lookups without restore-keys missed, although the family has entries (%s).", g.MissesNoRestoreKeys, costText),
			fmt.Sprintf("Add a fallback: restore-keys: %s. A partial hit restores the newest entry of the family, and the job updates it.", prefix),
			float64(g.MissesNoRestoreKeys)*cost, costBasis(BasisUpperBound))
	}

	if g.Hits+g.Partial >= MinSlowHits && g.RestoreP50MS > 0 && g.MissCostKnown && g.RestoreP50MS >= g.MissCostMS {
		hits := float64(g.Hits + g.Partial)
		avg := int64(0)
		if hits > 0 {
			avg = g.BytesRestored / int64(hits)
		}
		if g.MissCostMS <= 0 {
			add(KindSlowRestore,
				fmt.Sprintf("A hit restores %s in %s, but the jobs with a hit were not faster than the jobs with a miss.", gib(avg), sec(g.RestoreP50MS)),
				"Remove this cache step, or cache only the download store (for example the pnpm store or ~/.cache/pip) and not the installed tree. For Docker layers use a sticky disk (sticky=docker).",
				hits*restore+float64(g.Saves)*upload, BasisMeasured)
		} else {
			add(KindSlowRestore,
				fmt.Sprintf("A hit restores %s in %s and saves only %s of job time net.", gib(avg), sec(g.RestoreP50MS), sec(g.MissCostMS)),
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
			fmt.Sprintf("%d saves and %d lookups, and no hit.", g.Saves, g.Lookups),
			"Check that the save and the restore use the same paths and OS (the version changes with them) and a key that a later run can find. If no run can use the entry, remove the cache step.",
			float64(g.Saves)*upload, basis)
	}
	return out
}
