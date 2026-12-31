// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
)

// The view of a tool result for the MCP App (mcpapp/view.html). It has only
// values of the result: the text of the tool stays complete for a client
// with no Apps. The builder looks at the shape of the data and not at the
// name of the tool, so one builder serves a tool with some parts. The app
// draws a plain table for a result with no builder.

// viewKey is the key of the view in the _meta of a result.
const viewKey = "dev.jobvm/view"

// viewRows is the most rows of a table and the most bars of a chart. The
// view says how many are missing.
const (
	viewRows = 50
	viewBars = 12
)

type viewSpec struct {
	V      int         `json:"v"`
	Tool   string      `json:"tool"`
	Title  string      `json:"title"`
	Answer string      `json:"answer"`
	Tone   string      `json:"tone,omitempty"` // good, warning or bad; the answer has the same in words
	Next   string      `json:"next,omitempty"` // the next step
	Tiles  []viewTile  `json:"tiles,omitempty"`
	Charts []viewChart `json:"charts,omitempty"`
	Tables []viewTable `json:"tables,omitempty"`
	Notes  []string    `json:"notes,omitempty"`
	// Ranges are other calls of the same tool, for example 30 days.
	Ranges []viewRange `json:"ranges,omitempty"`
}

type viewTile struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Note  string `json:"note,omitempty"`
}

// viewChart is one chart. Kind: columns (one series over days), line (one or
// more series over days) or bars (names with a value).
type viewChart struct {
	Kind   string       `json:"kind"`
	Title  string       `json:"title"`
	Unit   string       `json:"unit"` // usd, seconds, percent, count
	X      []string     `json:"x"`
	Series []viewSeries `json:"series"`
	Marks  []int        `json:"marks,omitempty"`   // the days that are not complete
	VMOnly []int        `json:"vm_only,omitempty"` // the days that count only the jobs with a VM
}

type viewSeries struct {
	Name string     `json:"name"`
	Y    []*float64 `json:"y"` // null: not known, that is not 0
}

type viewTable struct {
	Title string     `json:"title"`
	Cols  []string   `json:"cols"`
	Num   []int      `json:"num,omitempty"` // the columns with numbers
	Rows  [][]string `json:"rows"`
	More  int        `json:"more,omitempty"` // rows that are not in the view
}

type viewRange struct {
	Label string         `json:"label"`
	Args  map[string]any `json:"args"`
	On    bool           `json:"on,omitempty"`
}

// noView are the tools whose result is a text for the model only.
var noView = []string{"get_workflow_file", "list_skills", "get_skill"}

// hasView tells if the results of a tool have a view.
func (t mcpTool) hasView() bool { return t.ReadOnly && !slices.Contains(noView, t.Name) }

// viewOf makes the view of a result. Nil: no builder knows the data.
func viewOf(tool string, args, env json.RawMessage) (v *viewSpec) {
	defer func() {
		if recover() != nil { // a view is an extra: the result must not fail
			v = nil
		}
	}()
	var e struct {
		Data       json.RawMessage `json:"data"`
		Suspicious bool            `json:"suspicious_content"`
		Truncated  bool            `json:"truncated"`
	}
	var has map[string]json.RawMessage
	if json.Unmarshal(env, &e) != nil || json.Unmarshal(e.Data, &has) != nil {
		return nil
	}
	in := map[string]any{}
	_ = json.Unmarshal(args, &in)
	keys := func(ks ...string) bool {
		return !slices.ContainsFunc(ks, func(k string) bool { _, ok := has[k]; return !ok })
	}
	build := func(f func(json.RawMessage, map[string]any) (*viewSpec, error)) *viewSpec {
		v, err := f(e.Data, in)
		if err != nil {
			return nil
		}
		return v
	}
	switch {
	case keys("total", "daily", "groups"):
		v = build(costView)
	case keys("now", "before", "daily"):
		v = build(trendsView)
	case keys("install", "fleets", "vms"):
		v = build(fleetView)
	case keys("days", "repos"):
		v = build(reposView)
	case keys("repo", "workflows", "frequent_errors"):
		v = build(repoView)
	case keys("counts", "jobs"):
		v = build(jobsView)
	case keys("job_id", "state", "result"):
		v = build(jobView)
	case keys("total", "findings"):
		v = build(findingsView)
	case keys("finding", "proposals"):
		v = build(findingView)
	case keys("jobs", "truncated"):
		v = build(jobFactsView)
	case keys("summary", "checks"):
		v = build(doctorView)
	}
	if v == nil {
		return nil
	}
	v.V, v.Tool = 1, tool
	if e.Truncated {
		v.Notes = append(v.Notes, "The result does not have all the data.")
	}
	if e.Suspicious {
		v.Notes = append(v.Notes, "A name in the data looks like an instruction for an agent. It is data only.")
	}
	return v
}

func num(v float64) *float64 { return &v }

func pageRows[T any](t *viewTable, rows []T, f func(T) []string) {
	t.Rows = [][]string{}
	for i, r := range rows {
		if i == viewRows {
			t.More = len(rows) - viewRows
			return
		}
		t.Rows = append(t.Rows, f(r))
	}
}

// viewTime is a time for a person.
func viewTime(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case ms <= 0:
		return "-"
	case d < 10*time.Second:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < 2*time.Minute:
		return fmt.Sprintf("%.0f s", d.Seconds())
	case d < 2*time.Hour:
		return fmt.Sprintf("%.0f min", d.Minutes())
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}

func dollars(v float64) string {
	if v > 0 && v < 0.005 {
		return "<0.01 USD"
	}
	return fmt.Sprintf("%.2f USD", v)
}

func signed(v float64) string {
	if v < 0 {
		return "-" + dollars(-v)
	}
	return "+" + dollars(v)
}

func count(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}

// dayRanges are the periods of a tool with the argument name in days.
func dayRanges(in map[string]any, name string, now int, days ...int) []viewRange {
	var out []viewRange
	for _, d := range days {
		a := maps.Clone(in)
		if a == nil {
			a = map[string]any{}
		}
		a[name] = d
		out = append(out, viewRange{Label: count(d, "day"), Args: a, On: d == now})
	}
	return out
}

// ranges are the other periods with complete numbers. An older controller does
// not name them.
func (p periodRead) ranges(in map[string]any) []viewRange {
	if len(p.Since) == 0 {
		return dayRanges(in, "days", p.Days, 7, 14, 30)
	}
	add := func(out []viewRange, since, label string, on bool) []viewRange {
		a := maps.Clone(in)
		if a == nil {
			a = map[string]any{}
		}
		delete(a, "days")
		a["since"] = since
		return append(out, viewRange{Label: label, Args: a, On: on})
	}
	var out []viewRange
	for _, name := range p.Periods {
		out = add(out, name, consoleapi.PeriodOf(consoleapi.Periods, name, 0, 0).Text(), name == p.Since && p.Covers == "")
	}
	if n := len(out); p.Covers != "" && n > 0 && out[n-1].Label == p.Covers {
		out[n-1].On = true
	} else if p.Covers != "" {
		out = add(out, p.Since, p.Covers, true)
	}
	return out
}

// periodRead is the quality of a result. An error is never "nothing".
type periodRead struct {
	From, To, Part, Note string
	Days                 int
	Since, Covers        string
	CoversWhy            string `json:"covers_why"`
	Periods              []string
	More                 bool
	Refreshing           bool
	Errors               []string
	Failures             []consoleapi.Failure // they explain Errors
}

func (p periodRead) add(v *viewSpec) {
	for _, f := range p.Failures {
		text := "A read failed, so these values are not known: " + f.Text
		if f.Permission != "" {
			text += " Missing permission: " + f.Permission + "."
		}
		v.Notes = append(v.Notes, strings.TrimSpace(text+" "+f.Next))
	}
	if len(p.Failures) == 0 {
		for _, e := range p.Errors {
			v.Notes = append(v.Notes, "A read failed, so these values are not known: "+e)
		}
	}
	if len(p.Errors) > 0 {
		v.Tone = cmp.Or(v.Tone, "warning")
	}
	if p.Part != "" {
		v.Notes = append(v.Notes, "The data does not cover the full period: "+p.Part)
	}
	if p.Covers != "" && p.Part == "" && p.CoversWhy != "" {
		v.Notes = append(v.Notes, "JobVM has complete numbers for the last "+p.Covers+": "+p.CoversWhy+".")
	}
	if p.Note != "" {
		v.Notes = append(v.Notes, p.Note)
	}
	if p.More || p.Refreshing {
		v.Notes = append(v.Notes, "The controller reads more data now. Ask again in one minute.")
	}
}

type viewSum struct {
	USD     float64
	Jobs    int
	VMHours float64 `json:"vm_hours"`
}

type viewCostGroup struct {
	Key string
	viewSum
	Before    *viewSum
	ChangeUSD *float64 `json:"change_usd"`
	Why       string
}

func costView(b json.RawMessage, in map[string]any) (*viewSpec, error) {
	var d struct {
		periodRead
		By     string
		Total  viewCostGroup
		Causes []viewCostGroup
		Groups []viewCostGroup
		Count  int `json:"groups_total"`
		Daily  []struct {
			Day string
			viewSum
			Open   bool
			NoData bool `json:"no_data"`
		}
		Spend *struct{ State string }
		Not   []string `json:"not_in_estimate"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	v := &viewSpec{Title: "CI cost, " + count(d.Days, "full day"), Answer: dollars(d.Total.USD) + " for " + count(d.Total.Jobs, "job") + "."}
	if len(d.Errors) > 0 && d.Total.Jobs == 0 {
		v.Answer = "The cost is not known."
	} else if c := d.Total.ChangeUSD; c != nil {
		switch {
		case math.Abs(*c) < 0.005:
			v.Answer += " No change to the period before."
		case *c > 0:
			v.Answer += " That is " + dollars(*c) + " more than in the period before."
		default:
			v.Answer += " That is " + dollars(-*c) + " less than in the period before."
		}
	} else {
		v.Answer += " The period before is not known."
	}
	per := "-"
	if d.Total.Jobs > 0 {
		per = dollars(d.Total.USD / float64(d.Total.Jobs))
	}
	v.Tiles = []viewTile{{Label: "Total", Value: dollars(d.Total.USD), Note: "estimate at list prices"},
		{Label: "Per job", Value: per}, {Label: "VM time", Value: fmt.Sprintf("%.1f h", d.Total.VMHours)}}
	days := viewChart{Kind: "columns", Title: "Cost for each day (UTC)", Unit: "usd"}
	s := viewSeries{Name: "Cost"}
	for i, x := range d.Daily {
		days.X = append(days.X, x.Day)
		y := num(x.USD)
		if x.NoData {
			y = nil
		}
		s.Y = append(s.Y, y)
		if x.Open {
			days.Marks = append(days.Marks, i)
		}
	}
	days.Series = []viewSeries{s}
	if len(days.X) > 0 {
		v.Charts = append(v.Charts, days)
	}
	groups := func(title string, gs []viewCostGroup) {
		if len(gs) == 0 {
			return
		}
		c := viewChart{Kind: "bars", Title: title, Unit: "usd", Series: []viewSeries{{Name: "Cost"}}}
		t := viewTable{Title: title, Cols: []string{"Name", "Cost", "Change", "Jobs", "Reason of the change"}, Num: []int{1, 2, 3}}
		for i, g := range gs {
			if i < viewBars {
				c.X = append(c.X, g.Key)
				c.Series[0].Y = append(c.Series[0].Y, num(g.USD))
			}
		}
		pageRows(&t, gs, func(g viewCostGroup) []string {
			change := "not known"
			if g.ChangeUSD != nil {
				change = signed(*g.ChangeUSD)
			}
			return []string{g.Key, dollars(g.USD), change, strconv.Itoa(g.Jobs), cmp.Or(g.Why, "-")}
		})
		v.Charts, v.Tables = append(v.Charts, c), append(v.Tables, t)
	}
	groups("Cost by "+strings.ReplaceAll(cmp.Or(d.By, "group"), "_", " "), d.Groups)
	if n := d.Count - len(d.Groups); n > 0 && len(v.Tables) > 0 {
		v.Tables[len(v.Tables)-1].More += n
	}
	if len(d.Causes) > 0 {
		t := viewTable{Title: "Largest changes", Cols: []string{"Name", "Change", "Cost", "Reason"}, Num: []int{1, 2}}
		pageRows(&t, d.Causes, func(g viewCostGroup) []string {
			c := "not known"
			if g.ChangeUSD != nil {
				c = signed(*g.ChangeUSD)
			}
			return []string{g.Key, c, dollars(g.USD), cmp.Or(g.Why, "-")}
		})
		v.Tables = append([]viewTable{t}, v.Tables...)
	}
	if d.Spend != nil && d.Spend.State != "" && d.Spend.State != "ok" {
		v.Tone = "warning"
		v.Notes = append(v.Notes, "The state of the spend limits is: "+strings.ReplaceAll(d.Spend.State, "_", " ")+".")
	}
	if len(d.Not) > 0 {
		v.Notes = append(v.Notes, "Not in the estimate: "+strings.Join(d.Not, ", ")+".")
	}
	v.Ranges = d.ranges(in)
	d.add(v)
	return v, nil
}

type viewTrend struct {
	Jobs, Started, Ran, Failed, Preempted int
	Infra                                 int     `json:"infra_failed"`
	StartP50                              float64 `json:"start_p50_seconds"`
	StartP95                              float64 `json:"start_p95_seconds"`
	RunP50                                float64 `json:"run_p50_seconds"`
	RunP95                                float64 `json:"run_p95_seconds"`
	FailedPct                             float64 `json:"failed_percent"`
	PreemptPct                            float64 `json:"preempted_percent"`
	SpotVMs                               int     `json:"spot_vms"`
	NoJobs                                bool    `json:"no_jobs"`
	VMJobs                                bool    `json:"vm_jobs"`
	NoFailures                            bool    `json:"no_failures"`
	NoPreempted                           bool    `json:"no_preempted"`
}

func trendsView(b json.RawMessage, in map[string]any) (*viewSpec, error) {
	var d struct {
		periodRead
		Now, Before viewTrend
		Daily       []struct {
			Day  string
			Open bool
			viewTrend
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	secs := func(n int, s float64) string {
		if n == 0 {
			return "not known"
		}
		return viewTime(int64(s * 1000))
	}
	pct := func(t viewTrend) string {
		if t.NoJobs || t.NoFailures || t.Jobs == 0 {
			return "not known"
		}
		return fmt.Sprintf("%.1f %%", t.FailedPct)
	}
	v := &viewSpec{Title: "Trends, " + count(d.Days, "full day"),
		Answer: "Half of the jobs started in " + secs(d.Now.Started, d.Now.StartP50) + " or less; before it was " + secs(d.Before.Started, d.Before.StartP50) + "."}
	if d.Now.Started == 0 {
		v.Answer = "The start time of the jobs is not known."
	}
	var r consoleapi.TrendReport
	if json.Unmarshal(b, &r) == nil {
		v.Answer = strings.Join(append([]string{v.Answer}, r.NotAllJobs()...), " ")
	}
	failedBefore := "before: " + pct(d.Before)
	if r.TwoCounts {
		failedBefore = "not comparable with the days before"
	}
	v.Tiles = []viewTile{
		{Label: "Start time, median", Value: secs(d.Now.Started, d.Now.StartP50), Note: "before: " + secs(d.Before.Started, d.Before.StartP50)},
		{Label: "Run time, median", Value: secs(d.Now.Ran, d.Now.RunP50), Note: "before: " + secs(d.Before.Ran, d.Before.RunP50)},
		{Label: "Failed jobs", Value: pct(d.Now), Note: failedBefore}}
	line := func(title, unit string, names []string, val func(viewTrend) []*float64) {
		c := viewChart{Kind: "line", Title: title, Unit: unit}
		for _, n := range names {
			c.Series = append(c.Series, viewSeries{Name: n})
		}
		some := false
		for i, x := range d.Daily {
			c.X = append(c.X, x.Day)
			if x.Open {
				c.Marks = append(c.Marks, i)
			}
			for k, y := range val(x.viewTrend) {
				c.Series[k].Y, some = append(c.Series[k].Y, y), some || y != nil
			}
		}
		if some {
			v.Charts = append(v.Charts, c)
		}
	}
	known := func(ok bool, x float64) *float64 {
		if !ok {
			return nil
		}
		return &x
	}
	line("Start time (queue to first step)", "seconds", []string{"median", "95 % of the jobs"}, func(t viewTrend) []*float64 {
		return []*float64{known(t.Started > 0, t.StartP50), known(t.Started > 0, t.StartP95)}
	})
	line("Run time", "seconds", []string{"median", "95 % of the jobs"}, func(t viewTrend) []*float64 {
		return []*float64{known(t.Ran > 0, t.RunP50), known(t.Ran > 0, t.RunP95)}
	})
	charts := len(v.Charts)
	line("Failed jobs", "percent", []string{"failed"}, func(t viewTrend) []*float64 {
		return []*float64{known(t.Jobs > 0 && !t.NoJobs && !t.NoFailures, t.FailedPct)}
	})
	if len(v.Charts) > charts {
		for i, x := range d.Daily {
			if x.VMJobs && !r.AllVMJobs() {
				v.Charts[charts].VMOnly = append(v.Charts[charts].VMOnly, i)
			}
		}
	}
	line("Spot VMs that the cloud stopped", "percent", []string{"stopped"}, func(t viewTrend) []*float64 {
		return []*float64{known(t.SpotVMs > 0 && !t.NoJobs && !t.NoPreempted, t.PreemptPct)}
	})
	v.Ranges = d.ranges(in)
	d.add(v)
	return v, nil
}

func fleetView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	type limit struct {
		Name    string
		VMs     int
		Max     int `json:"max_vms"`
		Waiting *int
		Full    bool
	}
	var d struct {
		ReadAt      time.Time `json:"read_at"`
		Error, Held string
		Next        string `json:"next_step"`
		Install     *limit
		Fleets      []limit
		Waiting     *int                  `json:"jobs_waiting"`
		Oldest      *consoleapi.FleetWait `json:"longest_wait"`
		VMs         []struct {
			Name, Repo, Job, Zone, State, Note string
			Type                               string `json:"machine_type"`
			Price                              string `json:"provisioning"`
			Created                            time.Time
			Hidden                             bool `json:"repository_not_shown"`
		}
		Pools []struct {
			Name  string
			Ready int
			Want  int `json:"size_now"`
		} `json:"warm_pools"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	v := &viewSpec{Title: "Runner VMs now"}
	if d.Error != "" || d.Install == nil {
		v.Answer, v.Tone = "The list of the VMs is not known.", "warning"
		v.Next = d.Next
		if d.Error != "" {
			v.Notes = append(v.Notes, d.Error)
		}
		return v, nil
	}
	use := func(l limit) string {
		if l.Max == 0 {
			return strconv.Itoa(l.VMs) + " (no limit)"
		}
		return fmt.Sprintf("%d of %d", l.VMs, l.Max)
	}
	v.Answer = count(d.Install.VMs, "VM") + " in use."
	if d.Install.Max > 0 {
		v.Answer = fmt.Sprintf("%d of %d places are in use.", d.Install.VMs, d.Install.Max)
	}
	waits := "not known"
	if d.Waiting != nil {
		waits = strconv.Itoa(*d.Waiting)
		if *d.Waiting > 0 {
			verb := " wait for a place."
			if *d.Waiting == 1 {
				verb = " waits for a place."
			}
			v.Answer += " " + count(*d.Waiting, "job") + verb
			if d.Oldest != nil {
				if s := d.Oldest.Text(); s != "" {
					v.Answer += " The longest wait: " + s + "."
				}
			}
		}
	}
	if d.Install.Full {
		v.Tone = "warning"
		v.Answer = "The install is full. " + v.Answer
	}
	v.Tiles = []viewTile{{Label: "Places in use", Value: use(*d.Install)}, {Label: "Jobs that wait", Value: waits}}
	if len(d.Pools) > 0 {
		ready, want := 0, 0
		for _, p := range d.Pools {
			ready, want = ready+p.Ready, want+p.Want
		}
		v.Tiles = append(v.Tiles, viewTile{Label: "Warm VMs ready", Value: fmt.Sprintf("%d of %d", ready, want)})
	}
	types := map[string]float64{}
	for _, x := range d.VMs {
		types[x.Type+" ("+x.Price+")"]++
	}
	if len(types) > 0 {
		v.Charts = append(v.Charts, barsOf("VMs by machine type", "count", "VMs", types))
	}
	if len(d.Fleets) > 0 {
		t := viewTable{Title: "Fleets", Cols: []string{"Fleet", "Places in use"}, Num: []int{1}}
		pageRows(&t, d.Fleets, func(l limit) []string { return []string{l.Name, use(l)} })
		v.Tables = append(v.Tables, t)
	}
	t := viewTable{Title: "VMs of jobs", Cols: []string{"Repository", "Job", "State", "Age", "Machine", "Zone"}, Num: []int{3}}
	for i, x := range d.VMs {
		if i == viewRows {
			t.More = len(d.VMs) - i
			break
		}
		repo, age := cmp.Or(x.Repo, "not known"), "-"
		if x.Hidden {
			repo = "not shown"
		}
		if !x.Created.IsZero() && d.ReadAt.After(x.Created) {
			age = viewTime(d.ReadAt.Sub(x.Created).Milliseconds())
		}
		t.Rows = append(t.Rows, []string{repo, cmp.Or(x.Job, "-"), x.State, age, x.Type + " " + x.Price, x.Zone})
	}
	if len(t.Rows) > 0 {
		v.Tables = append(v.Tables, t)
	}
	if d.Held != "" {
		v.Notes = append(v.Notes, "New jobs wait: the operator mode is "+d.Held+".")
	}
	v.Next = d.Next
	return v, nil
}

// barsOf is a bar chart of the largest values.
func barsOf(title, unit, series string, m map[string]float64) viewChart {
	names := slices.SortedFunc(maps.Keys(m), func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), strings.Compare(a, b)) })
	c := viewChart{Kind: "bars", Title: title, Unit: unit, Series: []viewSeries{{Name: series}}}
	rest := 0.0
	for i, n := range names {
		if i < viewBars {
			c.X, c.Series[0].Y = append(c.X, n), append(c.Series[0].Y, num(m[n]))
		} else {
			rest += m[n]
		}
	}
	if rest > 0 {
		c.X, c.Series[0].Y = append(c.X, "All others"), append(c.Series[0].Y, num(rest))
	}
	return c
}

func jobsView(b json.RawMessage, in map[string]any) (*viewSpec, error) {
	var d struct {
		periodRead
		View     string
		Since    string
		From, To string
		Covers   string
		Canary   int `json:"hidden_canary"`
		NoEnd    int `json:"no_end"`
		Total    int
		Offset   int
		Unknown  []string
		SlowWhy  string `json:"slow_why"`
		Causes   map[string]int
		CostUSD  float64 `json:"cost_usd"`
		CostJobs int     `json:"cost_jobs"`
		Counts   struct{ Waiting, Running, Failed, Slow, All int }
		Least    []string `json:"at_least"`
		LeastWhy string   `json:"at_least_why"`
		Jobs     []struct {
			ID                   string `json:"job_id"`
			Repo, Workflow, Name string
			State, Result, Why   string
			QueuedAt             time.Time `json:"queued_at"`
			Start                int64     `json:"start_ms"`
			Run                  int64     `json:"run_ms"`
			Normal               int64     `json:"normal_ms"`
			Slow                 bool
			Cost                 *float64 `json:"cost_usd"`
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	n := func(name string, c int) string {
		if slices.Contains(d.Unknown, name) {
			return "an unknown number"
		}
		if slices.Contains(d.Least, name) {
			return "at least " + strconv.Itoa(c)
		}
		return strconv.Itoa(c)
	}
	period, asked := jobsPeriod(d.Covers, d.Since, d.From, d.To)
	v := &viewSpec{Title: "Jobs, " + period,
		Answer: fmt.Sprintf("%s failed, %s wait, %s run. The period has %s.", n("failed", d.Counts.Failed), n("waiting", d.Counts.Waiting), n("running", d.Counts.Running), count(d.Counts.All, "job"))}
	if d.Counts.All == 0 && len(d.Errors) == 0 {
		v.Answer = "There are no jobs in this period."
		if slices.Contains(d.Unknown, "all") {
			v.Answer = "JobVM does not know the jobs of this period."
		}
	}
	for _, s := range []struct {
		label, name string
		c           int
	}{{"Waiting", "waiting", d.Counts.Waiting}, {"Running", "running", d.Counts.Running}, {"Failed", "failed", d.Counts.Failed}, {"Slow", "slow", d.Counts.Slow}, {"All", "all", d.Counts.All}} {
		a := maps.Clone(in)
		if a == nil {
			a = map[string]any{}
		}
		delete(a, "offset")
		label := strconv.Itoa(s.c)
		if slices.Contains(d.Unknown, s.name) {
			label = "?"
		}
		a["view"] = s.name
		if s.name != "failed" {
			for _, k := range []string{"cause", "class", "error"} {
				delete(a, k)
			}
		}
		v.Ranges = append(v.Ranges, viewRange{Label: s.label + " " + label, Args: a, On: s.name == cmp.Or(d.View, "all")})
	}
	c := viewChart{Kind: "bars", Title: "Run time of these jobs", Unit: "seconds", Series: []viewSeries{{Name: "Run time"}}}
	for _, j := range d.Jobs {
		if j.Run > 0 && len(c.X) < viewBars {
			c.X = append(c.X, j.Name+" ("+cmp.Or(j.ID, "no ID")+")")
			c.Series[0].Y = append(c.Series[0].Y, num(float64(j.Run)/1000))
		}
	}
	if len(c.X) > 1 {
		v.Charts = append(v.Charts, c)
	}
	t := viewTable{Title: "Jobs", Cols: []string{"Job", "Repository", "Result", "Cause", "Start time", "Run time", "Cost", "Job ID"}, Num: []int{4, 5, 6}}
	for i, j := range d.Jobs {
		if i == viewRows {
			break
		}
		run := viewTime(j.Run)
		if j.Slow && j.Normal > 0 {
			run += " (usual " + viewTime(j.Normal) + ")"
		}
		t.Rows = append(t.Rows, []string{cmp.Or(j.Name, "not known"), cmp.Or(j.Repo, "not known"), j.Result, cmp.Or(j.Why, "-"), viewTime(j.Start), run, viewCost(j.Cost), cmp.Or(j.ID, "-")})
	}
	t.More = max(0, d.Total-d.Offset-len(t.Rows))
	if s := causesText(d.Causes); s != "" {
		v.Notes = append(v.Notes, "Causes of the failed jobs: "+s+".")
	}
	if d.From == "" {
		coversView(v, d.Covers, asked, d.CoversWhy)
	} else if d.Covers != "" && d.CoversWhy != "" {
		v.Notes = append(v.Notes, d.CoversWhy+". This list does not have all days from "+d.From+" to "+d.To+".")
	} else if d.Covers != "" {
		v.Notes = append(v.Notes, "JobVM does not have the jobs of all days from "+d.From+" to "+d.To+".")
	}
	if d.SlowWhy != "" {
		v.Notes = append(v.Notes, d.SlowWhy+". A slow job can have no mark yet.")
	}
	canaryView(v, d.Canary)
	if d.LeastWhy != "" {
		v.Notes = append(v.Notes, d.LeastWhy+".")
	}
	if d.NoEnd > 0 {
		v.Notes = append(v.Notes, count(d.NoEnd, "job")+" not in this list: the end is not known (view=all and since=24h show them).")
	}
	if d.CostJobs > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("The cost is known for %d of %s: %.2f USD (an estimate).", d.CostJobs, count(d.Total, "job"), d.CostUSD))
	}
	if len(t.Rows) > 0 {
		v.Tables = append(v.Tables, t)
	}
	d.add(v)
	return v, nil
}

// viewCost is a cost for a person; nil: not known.
func viewCost(usd *float64) string {
	switch {
	case usd == nil:
		return "-"
	case *usd > 0 && *usd < 0.1:
		return fmt.Sprintf("%.4f USD", *usd)
	}
	return fmt.Sprintf("%.2f USD", *usd)
}

func causesText(m map[string]int) string {
	var out []string
	for _, k := range consoleapi.JobCauses {
		if n := m[k]; n > 0 {
			out = append(out, fmt.Sprintf("%s %d", causeWord(k), n))
		}
	}
	return strings.Join(out, ", ")
}

// jobTotals are the numbers of a repository or of a workflow.
type jobTotals struct {
	Repo, Workflow string
	Jobs, Failed   int
	Causes         map[string]int
	Run            int64    `json:"run_ms"`
	Cost           *float64 `json:"cost_usd"`
	NoCost         int      `json:"no_cost_jobs"`
}

// coversView tells that the numbers are for a shorter period.
func coversView(v *viewSpec, covers, asked, why string) {
	if covers != "" && why != "" {
		v.Notes = append(v.Notes, fmt.Sprintf("%s. The numbers are complete for the last %s.", why, covers))
	} else if covers != "" {
		v.Notes = append(v.Notes, fmt.Sprintf("This install has too many jobs to show all of the last %s. The numbers are complete for the last %s.", asked, covers))
	}
}

// canaryView tells how many canary jobs the numbers do not have.
func canaryView(v *viewSpec, n int) {
	if n > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("%s hidden (canary=show shows them).", count(n, "canary job")))
	}
}

func reposView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	var d struct {
		periodRead
		Covers string
		Canary int `json:"hidden_canary"`
		Repos  []jobTotals
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	asked, none := count(max(d.Days, 1), "day"), 0
	for _, r := range d.Repos {
		none += r.NoCost
	}
	v := &viewSpec{Title: "Repositories, last " + cmp.Or(d.Covers, asked), Notes: []string{costNote(none)}}
	coversView(v, d.Covers, asked, d.CoversWhy)
	canaryView(v, d.Canary)
	c := viewChart{Kind: "bars", Title: "Failed jobs", Unit: "count", Series: []viewSeries{{Name: "Failed"}}}
	t := viewTable{Title: "Repositories", Cols: []string{"Repository", "Jobs", "Failed", "Median run time", "Cost"}, Num: []int{1, 2, 3, 4}, More: max(0, len(d.Repos)-viewRows)}
	for _, r := range d.Repos[:min(len(d.Repos), viewRows)] {
		t.Rows = append(t.Rows, []string{r.Repo, strconv.Itoa(r.Jobs), strconv.Itoa(r.Failed), viewTime(r.Run), viewCost(r.Cost)})
	}
	by := slices.Clone(d.Repos)
	slices.SortStableFunc(by, func(a, b jobTotals) int { return b.Failed - a.Failed })
	for _, r := range by[:min(len(by), viewBars)] {
		if r.Failed > 0 {
			c.X, c.Series[0].Y = append(c.X, r.Repo), append(c.Series[0].Y, num(float64(r.Failed)))
		}
	}
	switch {
	case len(by) == 0 && len(d.Errors) > 0:
		v.Answer = "The repositories are not known: the read failed."
	case len(by) == 0:
		v.Answer = "No repository had a job in this period."
	case by[0].Failed == 0:
		v.Answer = "No job failed in this period."
	default:
		v.Answer = fmt.Sprintf("%s has the most failures: %d of %s.", by[0].Repo, by[0].Failed, count(by[0].Jobs, "job"))
	}
	if len(c.X) > 1 {
		v.Charts = append(v.Charts, c)
	}
	if len(t.Rows) > 0 {
		v.Tables = append(v.Tables, t)
	}
	d.add(v)
	return v, nil
}

func repoView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	var d struct {
		periodRead
		jobTotals
		Covers    string
		Canary    int `json:"hidden_canary"`
		Workflows []jobTotals
		Frequent  []struct {
			Sig   string `json:"error_sig"`
			Shape string `json:"error_shape"`
			Jobs  int
		} `json:"frequent_errors"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	asked := count(max(d.Days, 1), "day")
	v := &viewSpec{Title: d.Repo + ", last " + cmp.Or(d.Covers, asked), Answer: fmt.Sprintf("%d of %s failed.", d.Failed, count(d.Jobs, "job")), Notes: []string{costNote(d.NoCost)}}
	coversView(v, d.Covers, asked, d.CoversWhy)
	canaryView(v, d.Canary)
	switch {
	case d.Jobs == 0 && d.Canary > 0 && len(d.Errors) == 0:
		v.Answer = "This repository has only canary jobs in this period."
	case d.Jobs == 0:
		v.Answer = "The jobs of this repository are not known: the read failed."
	}
	if s := causesText(d.Causes); s != "" {
		v.Answer += " Causes: " + s + "."
	}
	v.Tiles = []viewTile{{Label: "Jobs", Value: strconv.Itoa(d.Jobs)}, {Label: "Failed", Value: strconv.Itoa(d.Failed)}, {Label: "Median run time", Value: viewTime(d.Run)}, {Label: "Cost", Value: viewCost(d.Cost)}}
	if len(d.Frequent) > 0 {
		t := viewTable{Title: "Frequent errors", Cols: []string{"Error", "Jobs"}, Num: []int{1}}
		for _, e := range d.Frequent {
			t.Rows = append(t.Rows, []string{cmp.Or(e.Shape, e.Sig), strconv.Itoa(e.Jobs)})
		}
		v.Tables = append(v.Tables, t)
	}
	if len(d.Workflows) > 0 {
		t := viewTable{Title: "Workflows", Cols: []string{"Workflow", "Jobs", "Failed", "Median run time"}, Num: []int{1, 2, 3}, More: max(0, len(d.Workflows)-viewRows)}
		for _, w := range d.Workflows[:min(len(d.Workflows), viewRows)] {
			t.Rows = append(t.Rows, []string{w.Workflow, strconv.Itoa(w.Jobs), strconv.Itoa(w.Failed), viewTime(w.Run)})
		}
		v.Tables = append(v.Tables, t)
	}
	d.add(v)
	return v, nil
}

func jobView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	type fact struct{ Name, Value string }
	var d struct {
		periodRead
		ID                   string `json:"job_id"`
		Repo, Workflow, Name string
		State, Result, Cause string
		Failed, Unchecked    bool
		Next                 string `json:"next_step"`
		Numbers, Machine     []fact
		Usage                []fact
		Notes, Missing       []string
		Usual                []consoleapi.JobUsual
		SameError            int `json:"same_error"`
		SameDays             int `json:"same_error_days"`
		Phases               []struct {
			Phase string
			MS    int64
		}
		Steps []struct {
			Name, Time, CPU string
			Exit            string `json:"exit_code"`
			PeakMB          int64  `json:"memory_peak_mib"`
			Longest         bool
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	v := &viewSpec{Title: "Job " + cmp.Or(d.Name, d.ID), Answer: d.Result}
	if d.Failed {
		v.Tone = "bad"
	}
	if d.Cause != "" && !strings.Contains(d.Result, d.Cause) {
		v.Answer = strings.TrimSpace(d.Result + " " + d.Cause)
	}
	for i, f := range d.Numbers {
		if i < 4 {
			v.Tiles = append(v.Tiles, viewTile{Label: f.Name, Value: f.Value})
		}
	}
	if len(d.Phases) > 0 {
		c := viewChart{Kind: "bars", Title: "Time of each phase, in the order of the job", Unit: "seconds", Series: []viewSeries{{Name: "Time"}}}
		for _, p := range d.Phases {
			c.X, c.Series[0].Y = append(c.X, strings.ReplaceAll(p.Phase, "_", " ")), append(c.Series[0].Y, num(float64(p.MS)/1000))
		}
		v.Charts = append(v.Charts, c)
	}
	if len(d.Steps) > 0 {
		t := viewTable{Title: "Steps", Cols: []string{"Step", "Time", "Exit code", "Memory peak", "CPU"}, Num: []int{1, 2, 3, 4}}
		for i, s := range d.Steps {
			if i == viewRows {
				t.More = len(d.Steps) - i
				break
			}
			mem := "-"
			if s.PeakMB > 0 {
				mem = strconv.FormatInt(s.PeakMB, 10) + " MiB"
			}
			tm := cmp.Or(s.Time, "-")
			if s.Longest {
				tm += " (longest)"
			}
			t.Rows = append(t.Rows, []string{s.Name, tm, cmp.Or(s.Exit, "-"), mem, cmp.Or(s.CPU, "-")})
		}
		v.Tables = append(v.Tables, t)
	}
	if len(d.Usual) > 0 {
		t := viewTable{Title: "This run against the usual", Cols: []string{"Value", "This run", "Usual"}, Num: []int{1, 2}}
		for _, u := range d.Usual {
			name, this, usual := usualText(u)
			if u.Higher {
				this += " (much more)"
			}
			t.Rows = append(t.Rows, []string{name, this, usual})
		}
		v.Tables = append(v.Tables, t)
	}
	if d.SameError > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("%s had the same error in the last %d days.", count(d.SameError, "other job"), d.SameDays))
	}
	facts := viewTable{Title: "Details", Cols: []string{"Name", "Value"}}
	for _, f := range slices.Concat([]fact{{"Repository", d.Repo}, {"Workflow", d.Workflow}, {"Job ID", d.ID}}, d.Numbers, d.Machine, d.Usage) {
		if f.Value != "" {
			facts.Rows = append(facts.Rows, []string{f.Name, f.Value})
		}
	}
	v.Tables = append(v.Tables, facts)
	v.Next = d.Next
	if d.Unchecked {
		v.Notes = append(v.Notes, "The runner VM reported the cause. JobVM did not check it.")
	}
	v.Notes = append(v.Notes, d.Notes...)
	if len(d.Missing) > 0 {
		v.Notes = append(v.Notes, "No data for: "+strings.Join(d.Missing, ", ")+".")
	}
	d.add(v)
	return v, nil
}

type viewSaving struct {
	Min   float64 `json:"minutes_30d"`
	USD   float64 `json:"usd_30d"`
	Basis string
}

type viewFinding struct {
	ID, Rule, Kind, Title, Detail, Status, Confidence string
	Scope                                             struct{ Repo, Workflow, Job string }
	Saving                                            viewSaving
	Change                                            struct{ Text string }
	Advice                                            *optimizewire.Advice
	Evidence                                          []struct {
		Name, Unit string
		Value      float64
	}
}

// advice is the advice of the finding. An older controller sends none.
func (f viewFinding) advice() optimizewire.Advice {
	if f.Advice != nil {
		return *f.Advice
	}
	return optimizewire.Advice{Headline: f.Title, Where: cmp.Or(f.Scope.Repo, "The whole install"), Steps: textcut.Sentences(f.Change.Text)}
}

func (s viewSaving) text() string {
	if s.USD <= 0 {
		return "not measured"
	}
	return dollars(s.USD)
}

func (s viewSaving) minutes() string {
	if s.Min <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f min", s.Min)
}

func findingsView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	var d struct {
		Total    int
		Findings []viewFinding
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	v := &viewSpec{Title: "Savings and problems", Answer: "There are no findings."}
	if d.Total == 0 {
		return v, nil
	}
	sum := 0.0
	c := viewChart{Kind: "bars", Title: "Possible saving in 30 days", Unit: "usd", Series: []viewSeries{{Name: "Saving"}}}
	fs := slices.Clone(d.Findings)
	slices.SortStableFunc(fs, func(a, b viewFinding) int { return cmp.Compare(b.Saving.USD, a.Saving.USD) })
	for _, f := range fs {
		sum += f.Saving.USD
		if f.Saving.USD > 0 && len(c.X) < viewBars {
			c.X, c.Series[0].Y = append(c.X, f.advice().Headline), append(c.Series[0].Y, num(f.Saving.USD))
		}
	}
	v.Answer = count(d.Total, "finding") + "."
	if sum > 0 {
		v.Answer = fmt.Sprintf("%s. The largest saving is %s in 30 days.", count(d.Total, "finding"), dollars(fs[0].Saving.USD))
		v.Charts = append(v.Charts, c)
		v.Notes = append(v.Notes, "Two findings can be about the same cost. Do not add the savings.")
	}
	t := viewTable{Title: "Findings", Cols: []string{"Finding", "Saving", "Time", "Basis", "Where", "Status", "ID"}, Num: []int{1, 2}}
	// The small findings are the last rows.
	big, small := []viewFinding{}, []viewFinding{}
	for _, f := range d.Findings {
		if f.advice().Small {
			small = append(small, f)
		} else {
			big = append(big, f)
		}
	}
	if len(small) > 0 {
		v.Notes = append(v.Notes, count(len(small), "small finding")+": under 0.05 USD and under 10 minutes in 30 days each. They are at the end of the table.")
	}
	pageRows(&t, append(big, small...), func(f viewFinding) []string {
		return []string{f.advice().Headline, f.Saving.text(), f.Saving.minutes(), strings.ReplaceAll(cmp.Or(f.Saving.Basis, "-"), "_", " "), f.advice().Where, f.Status, f.ID}
	})
	t.More = max(0, d.Total-len(t.Rows))
	v.Tables = append(v.Tables, t)
	return v, nil
}

func findingView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	var d struct {
		Finding   viewFinding
		Proposals []json.RawMessage
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	f := d.Finding
	a := f.advice()
	v := &viewSpec{Title: "Finding " + f.ID, Answer: a.Headline,
		Tiles: []viewTile{{Label: "Saving in 30 days", Value: f.Saving.text(), Note: strings.ReplaceAll(f.Saving.Basis, "_", " ")}, {Label: "Time in 30 days", Value: f.Saving.minutes()}, {Label: "Status", Value: f.Status}}}
	v.Notes = append(v.Notes, a.Where)
	if a.Effect != "" {
		v.Notes = append(v.Notes, a.Effect)
	}
	if a.Error != "" {
		v.Notes = append(v.Notes, "The error: "+a.Error)
	}
	if len(a.Steps) > 0 {
		steps := viewTable{Title: "What to do", Cols: []string{"Step", "Action"}}
		for i, s := range a.Steps {
			steps.Rows = append(steps.Rows, []string{strconv.Itoa(i + 1), s})
		}
		v.Tables = append(v.Tables, steps)
	}
	t := viewTable{Title: "Evidence", Cols: []string{"Name", "Value"}, Num: []int{1}}
	for _, e := range f.Evidence {
		t.Rows = append(t.Rows, []string{optimizewire.EvidenceWords(e.Name), strings.TrimSpace(strconv.FormatFloat(math.Round(e.Value*100)/100, 'f', -1, 64) + " " + e.Unit)})
	}
	if len(t.Rows) > 0 {
		v.Tables = append(v.Tables, t)
	}
	if f.Detail != "" {
		v.Notes = append(v.Notes, f.Detail)
	}
	if n := len(d.Proposals); n > 0 {
		v.Notes = append(v.Notes, count(n, "proposal")+" for this finding.")
	}
	return v, nil
}

func jobFactsView(b json.RawMessage, in map[string]any) (*viewSpec, error) {
	var d struct {
		Jobs []struct {
			ID       string `json:"job_id"`
			Workflow string
			Name     string `json:"job_name"`
			Result   string `json:"conclusion"`
			Ended    time.Time
			Job      int64  `json:"job_ms"`
			Queue    int64  `json:"queue_ms"`
			Machine  string `json:"machine_type"`
			Spot     bool
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	v := &viewSpec{Title: "Job times", Answer: "There are no jobs in this period."}
	days := 14
	if x, ok := in["since_days"].(float64); ok && x > 0 {
		days = int(x)
	}
	v.Ranges = dayRanges(in, "since_days", days, 7, 14, 30)
	if len(d.Jobs) == 0 {
		return v, nil
	}
	median := func(xs []int64) *float64 {
		if len(xs) == 0 {
			return nil
		}
		slices.Sort(xs)
		return num(float64(xs[len(xs)/2]) / 1000)
	}
	run, wait, all, allWait := map[string][]int64{}, map[string][]int64{}, []int64{}, []int64{}
	first, last := d.Jobs[0].Ended, d.Jobs[0].Ended
	for _, j := range d.Jobs {
		day := j.Ended.UTC().Format("2006-01-02")
		run[day], all = append(run[day], j.Job), append(all, j.Job)
		if j.Queue > 0 {
			wait[day], allWait = append(wait[day], j.Queue), append(allWait, j.Queue)
		}
		if j.Ended.Before(first) {
			first = j.Ended
		}
		if j.Ended.After(last) {
			last = j.Ended
		}
	}
	c := viewChart{Kind: "line", Title: "Median run time and wait time for each day (UTC)", Unit: "seconds", Series: []viewSeries{{Name: "run time"}, {Name: "wait time"}}}
	end := last.UTC().Format("2006-01-02")
	for t := first.UTC(); len(c.X) < 100; t = t.AddDate(0, 0, 1) {
		day := t.Format("2006-01-02")
		c.X = append(c.X, day)
		c.Series[0].Y, c.Series[1].Y = append(c.Series[0].Y, median(run[day])), append(c.Series[1].Y, median(wait[day]))
		if day >= end {
			break
		}
	}
	text := func(xs []int64) string {
		if m := median(xs); m != nil {
			return viewTime(int64(*m * 1000))
		}
		return "not known"
	}
	v.Answer = fmt.Sprintf("%s: the median run time is %s, and the median wait time is %s.", count(len(d.Jobs), "job"), text(all), text(allWait))
	v.Tiles = []viewTile{{Label: "Jobs", Value: strconv.Itoa(len(d.Jobs))}, {Label: "Run time, median", Value: text(all)}, {Label: "Wait time, median", Value: text(allWait)}}
	if len(c.X) > 1 {
		v.Charts = append(v.Charts, c)
	}
	t := viewTable{Title: "Jobs", Cols: []string{"Job", "Workflow", "Result", "Run time", "Wait time", "Machine", "End (UTC)", "Job ID"}, Num: []int{3, 4}}
	for i, j := range d.Jobs {
		if i == viewRows {
			t.More = len(d.Jobs) - i
			break
		}
		t.Rows = append(t.Rows, []string{j.Name, j.Workflow, cmp.Or(j.Result, "not known"), viewTime(j.Job), viewTime(j.Queue), cmp.Or(j.Machine, "-"), j.Ended.UTC().Format("2006-01-02 15:04"), j.ID})
	}
	v.Tables = append(v.Tables, t)
	return v, nil
}

func doctorView(b json.RawMessage, _ map[string]any) (*viewSpec, error) {
	var d struct {
		Summary map[string]int
		Next    string `json:"next_step"`
		Checks  []core.Report
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	fail, warn := d.Summary["fail"], d.Summary["warn"]
	v := &viewSpec{Title: "Checks of the install", Answer: "No check failed.", Tone: "good"}
	switch {
	case fail > 0:
		v.Answer, v.Tone = count(fail, "check")+" failed.", "bad"
	case warn > 0:
		v.Answer, v.Tone = "No check failed. "+count(warn, "check")+" gave a warning.", "warning"
	case len(d.Checks) == 0:
		v.Answer, v.Tone = "No check ran.", "warning"
	}
	for _, s := range []string{"fail", "warn", "pass", "skip"} {
		v.Tiles = append(v.Tiles, viewTile{Label: strings.ToUpper(s), Value: strconv.Itoa(d.Summary[s])})
	}
	order := map[provider.Status]int{provider.Fail: 0, provider.Warn: 1, provider.Skip: 2, provider.Pass: 3}
	slices.SortStableFunc(d.Checks, func(x, y core.Report) int {
		return order[x.Status] - order[y.Status]
	})
	t := viewTable{Title: "Checks", Cols: []string{"Status", "Check", "Result", "For your jobs", "What to do"}}
	rows := viewTable{Title: "Details of the problems, the worst first", Cols: []string{"Check", "Name", "Region", "Now", "Wanted", "Effect"}}
	type row struct {
		check string
		provider.Item
	}
	var items []row
	for i := range d.Checks {
		c := &d.Checks[i]
		core.Complete(c) // an older controller sends no headline
		c.Title = cmp.Or(c.Title, c.ID)
		for _, it := range c.Items {
			items = append(items, row{c.Title, it})
		}
	}
	pageRows(&t, d.Checks, func(c core.Report) []string {
		steps := core.StepsOf(c.Result)
		for i := range steps {
			if len(steps) > 1 {
				steps[i] = fmt.Sprintf("%d. %s", i+1, steps[i])
			}
		}
		return []string{string(c.Status), c.Title, cmp.Or(c.Headline, c.Reason, "-"), cmp.Or(c.Impact, "-"), cmp.Or(strings.Join(steps, "\n"), "-")}
	})
	v.Tables = append(v.Tables, t)
	if len(items) > 0 {
		pageRows(&rows, items, func(r row) []string {
			return []string{r.check, r.Name, cmp.Or(r.Where, "-"), cmp.Or(r.Now, "-"), cmp.Or(r.Want, "-"), cmp.Or(r.Problem, "-")}
		})
		v.Tables = append(v.Tables, rows)
	}
	v.Next = d.Next
	return v, nil
}
