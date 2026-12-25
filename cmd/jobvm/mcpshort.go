// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The short answers of jobvm mcp. An agent pays for each byte of an answer
// and reads it again with each next question. The pages and the CLI (--json)
// have the full data, and so has the view of the app. "left_out" tells the
// agent what is not there and how to get it: a value that is left out must
// not look like "none".

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type object = map[string]any

// shortener shortens the data of one tool. It returns the notes for left_out.
// in are the arguments of the call.
type shortener func(d, in object) []string

// shorteners has the tools with more than the general rules (shortValue).
var shorteners = map[string]shortener{
	"get_overview":    shortOverview,
	"list_jobs":       shortJobs,
	"get_job":         shortJob,
	"query_events":    shortEvents,
	"get_health":      shortHealth,
	"get_capacity":    shortCapacity,
	"get_performance": shortPerformance,
	"get_cost":        shortCost,
	"list_findings":   shortFindings,
	"query_jobs":      shortFacts,
	"change_marker":   shortMarker,
	"get_operations":  shortOperations,
}

// noShort are the tools whose answer is a text that must stay as it is.
var noShort = []string{"get_workflow_file", "get_skill", "list_skills", "propose_change"}

// shortAnswer shortens an answer. An answer that it cannot read stays as it
// is.
func shortAnswer(tool string, args, env json.RawMessage) (out json.RawMessage) {
	out = env
	defer func() {
		if recover() != nil { // the full answer is also correct
			out = env
		}
	}()
	if slices.Contains(noShort, tool) {
		return env
	}
	var e map[string]json.RawMessage
	var d object
	dec := json.NewDecoder(bytes.NewReader(env))
	if dec.Decode(&e) != nil {
		return env
	}
	dec = json.NewDecoder(bytes.NewReader(e["data"]))
	dec.UseNumber()
	if dec.Decode(&d) != nil || d == nil {
		return env
	}
	in := object{}
	_ = json.Unmarshal(args, &in)
	var left []string
	if f := shorteners[tool]; f != nil {
		left = f(d, in)
	}
	addCovers(d)
	for _, k := range []string{"days", "daily"} {
		markWeekends(rows(d[k]))
	}
	d, _ = shortValue(d).(object)
	if len(left) > 0 {
		d["left_out"] = left
	}
	b, err := json.Marshal(d)
	if err != nil {
		return env
	}
	e["data"] = b
	if b, err = json.Marshal(e); err != nil {
		return env
	}
	return b
}

var nanoRE = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)\.\d+Z$`)

// shortValue removes the parts of a second from a time, the digits of a
// number that no person reads, and empty texts. null and an empty list stay:
// they can have a meaning.
func shortValue(v any) any {
	switch v := v.(type) {
	case object:
		for k, x := range v {
			if x == "" {
				delete(v, k)
				continue
			}
			v[k] = shortValue(x)
		}
	case []any:
		for i := range v {
			v[i] = shortValue(v[i])
		}
	case string:
		return nanoRE.ReplaceAllString(v, "${1}Z")
	case json.Number:
		return shortNumber(v)
	}
	return v
}

// shortNumber keeps 4 digits after the point, and 3 digits of a number that is
// smaller than that.
func shortNumber(n json.Number) json.Number {
	_, frac, ok := strings.Cut(n.String(), ".")
	f, err := n.Float64()
	if !ok || len(frac) <= 4 || err != nil || strings.ContainsAny(frac, "eE") {
		return n
	}
	s := strconv.FormatFloat(math.Round(f*1e4)/1e4, 'f', -1, 64)
	if math.Abs(f) < 0.01 {
		s = strconv.FormatFloat(f, 'g', 3, 64)
	}
	return json.Number(s)
}

// addNote adds a sentence to the field note.
func addNote(d object, s string) { d["note"] = strings.TrimSpace(text(d["note"]) + " " + s) }

// addCovers says in words that the data is shorter than the period of the
// call. Without it, an agent takes the oldest row for the start of a problem.
func addCovers(d object) {
	if c := text(d["covers"]); c != "" {
		addNote(d, "The data has only the last "+c+": what was before is not known.")
	}
}

// markWeekends marks the days of a weekend: few jobs and a low cost are then
// normal, and not missing data.
func markWeekends(days []object) {
	for _, x := range days {
		if t, err := time.Parse(time.DateOnly, text(x["day"])); err == nil && (t.Weekday() == time.Saturday || t.Weekday() == time.Sunday) {
			x["weekend"] = true
		}
	}
}

func rows(v any) []object {
	l, _ := v.([]any)
	var out []object
	for _, x := range l {
		if o, ok := x.(object); ok {
			out = append(out, o)
		}
	}
	return out
}

func drop(o object, keys ...string) {
	for _, k := range keys {
		delete(o, k)
	}
}

func number(v any) float64 {
	n, _ := v.(json.Number)
	f, _ := n.Float64()
	return f
}

func text(v any) string { s, _ := v.(string); return s }

// keep keeps the rows of the list k for which ok is true and returns the
// number of the other ones.
func keep(d object, k string, ok func(object) bool) int {
	l, is := d[k].([]any)
	if !is {
		return 0
	}
	n := len(l)
	d[k] = slices.DeleteFunc(l, func(x any) bool { o, is := x.(object); return is && !ok(o) })
	return n - len(d[k].([]any))
}

// shortProblem removes what the headline and the items of a check say again.
func shortProblem(p object) {
	if text(p["headline"]) != "" {
		drop(p, "reason", "title")
	}
	if len(rows(p["items"])) > 0 {
		drop(p, "details")
	}
}

func shortOverview(d, _ object) []string {
	cut := false
	for _, p := range rows(d["problems"]) {
		shortProblem(p)
		if len(text(p["headline"])) > 0 {
			_, had := p["details"]
			drop(p, "details")
			cut = cut || had
		}
		items := rows(p["items"])
		for _, x := range items {
			if x["command"] != nil {
				cut = true
				drop(x, "command")
			}
		}
		if len(items) > 3 {
			p["more_items"], cut = len(items)-3, true
			p["items"] = p["items"].([]any)[:3]
		}
	}
	if keep(d, "components", func(o object) bool { return o["status"] != "PASS" }) > 0 && len(d["components"].([]any)) == 0 {
		delete(d, "components")
	}
	left := []string{"how near the spend limits are: get_cost"}
	if cut {
		left = append(left, "items and commands of the problems: get_health part=checks")
	}
	return left
}

func shortHealth(d, _ object) []string {
	for _, p := range rows(d["checks"]) {
		shortProblem(p)
	}
	if n := keep(d, "alerts", func(o object) bool { return o["state"] != "clear" }); n > 0 {
		keep(d, "new_jobs", func(o object) bool { return o["state"] != "clear" })
		return []string{"the conditions that are clear"}
	}
	return nil
}

func shortJobs(d, in object) []string {
	if l, is := d["jobs"].([]any); (l == nil || is && len(l) == 0) && text(in["workflow"]) != "" {
		addNote(d, "No job matches. workflow is the name of a workflow, not its file: call without it to see the names.")
		return nil
	}
	n, sig := 0, false
	for _, j := range rows(d["jobs"]) {
		sig = sig || j["error_sig"] != nil
		if j["ended_at"] != nil {
			drop(j, "queued_at", "started_at") // start_ms and run_ms tell them
		}
		if j["state"] == "done" {
			drop(j, "url")
			n++
		}
	}
	var left []string
	if n > 0 {
		left = append(left, "the address of each passed job: get_job")
	}
	if sig && text(in["error"]) == "" {
		// same_error counts only the jobs that match the filters of this call.
		left = append(left, "the jobs of all repositories and names with one error: view=failed error=ERROR_SIG and no other filter; for older ones, list_findings rule=same_error")
	}
	return left
}

// shortJob removes the days of a count that is not there: "same_error_days"
// alone looks like an error that came on each of these days.
func shortJob(d, _ object) []string {
	if d["same_error"] == nil && d["same_error_days"] != nil {
		if d["error_sig"] != nil {
			d["same_error"] = json.Number("0")
		} else {
			drop(d, "same_error_days")
		}
	}
	if d["code"] == "quota" && d["state"] == "waiting" {
		return []string{"which quota is full, and its limit: get_capacity part=quotas"}
	}
	return nil
}

// shortEvents separates the two periods of an answer with event: the counts
// are of 24 hours, and the last events are of since.
func shortEvents(d, _ object) []string {
	event := text(d["event"])
	if event == "" {
		return nil
	}
	keep(d, "counts", func(o object) bool { return o["event"] == event })
	d["counts_24h"] = d["counts"]
	drop(d, "counts", "periods")
	if l, ok := d["last"].([]any); ok && d["no_last"] != true {
		addNote(d, fmt.Sprintf("last has %d events of the last %s, the newest first. When this is the limit of the call, there can be more. counts_24h has only the last 24 hours.", len(l), text(d["since"])))
	}
	return nil
}

func shortCapacity(d, _ object) []string {
	for _, b := range rows(d["bursts"]) {
		if item, _ := b["item"].(object); item != nil && item["command"] == b["command"] {
			drop(b, "command")
		}
	}
	l, _ := d["labels"].(object)
	if ps := rows(l["default_presets"]); len(ps) > 0 {
		var names []any
		for _, p := range ps {
			names = append(names, p["runs_on"])
		}
		l["default_presets"] = names
	}
	if d["quotas"] != nil {
		for _, q := range rows(d["quotas"]) {
			if q["need"] != nil { // not the need of one job
				q["need_at_peak"] = q["need"]
				drop(q, "need")
			}
		}
		return []string{"the limit of the install (max_vms, max_vcpus) and the VMs that run: part=fleet"}
	}
	return nil
}

func shortPerformance(d, in object) []string {
	r, _ := d["report"].(object)
	for _, g := range rows(r["groups"]) {
		for _, k := range []string{"restore_p50_ms", "upload_p50_ms"} {
			if number(g[k]) == 0 {
				drop(g, k) // not measured
			}
		}
		switch {
		case g["miss_cost_known"] == false:
			drop(g, "miss_cost_ms")
		case g["miss_cost_ms"] != nil && number(g["miss_cost_ms"]) <= 0:
			drop(g, "miss_cost_ms", "miss_cost_max_ms", "miss_cost_known")
			g["miss_cost"] = "the jobs with a miss were not slower"
		}
	}
	if len(rows(r["groups"])) > 0 {
		addNote(d, "hit_rate is (hits + partial_hits) / lookups. A partial hit restores an older entry with restore-keys.")
	}
	if len(rows(r["phases"])) > 0 {
		return []string{"the start time from the queue to the first step, p50 and p95, for each day: get_cost part=trends"}
	}
	if number(r["minutes_saved"]) == 0 { // no saving is known
		drop(r, "minutes_saved")
	}
	if fs := rows(r["findings"]); len(fs) > 0 {
		r["findings"] = sameFindings(fs)
	}
	for _, s := range rows(r["suggestions"]) {
		drop(s, "mem_p95_pct", "mem_max_pct", "run_days") // the values in GB are there
	}
	if text(in["repo"]) == "" {
		if n := keep(r, "suggestions", func(o object) bool {
			return o["suggest_type"] != nil || o["suggest_cpu"] != nil || o["oom_kills"] != nil || o["notes"] != nil || o["findings"] != nil
		}); n > 0 {
			return []string{fmt.Sprintf("%d jobs with no suggestion (the size is good, or there are few data): call with repo", n)}
		}
	}
	return nil
}

// sameFindings makes one row of the cache findings that have the same problem
// and the same fix in more than one repository.
func sameFindings(fs []object) []any {
	var out []any
	at := map[string]object{}
	for _, f := range fs {
		drop(f, "keys", "event_days", "data_days")
		if number(f["minutes_30d"]) == 0 { // no saving is known
			drop(f, "minutes_30d", "minutes_saved")
		}
		k := fmt.Sprint(f["kind"], f["family"], f["fix"], f["minutes_30d"])
		first, ok := at[k]
		if !ok {
			at[k] = f
			out = append(out, f)
			continue
		}
		also, _ := first["same_in"].([]any)
		first["same_in"] = append(also, f["repo"])
	}
	return out
}

// shortStat removes the values of a trend that are not known: they are 0.
func shortStat(o object) {
	var unknown []any
	if o["no_failures"] == true {
		drop(o, "failed", "infra_failed", "failed_percent", "no_failures")
		unknown = append(unknown, "failures")
	}
	if o["no_preempted"] == true {
		drop(o, "preempted", "preempted_percent", "no_preempted")
		unknown = append(unknown, "preemptions")
	}
	if unknown != nil {
		o["not_known"] = unknown
	}
	drop(o, "started", "ran")
}

func shortCost(d, in object) []string {
	if now, ok := d["now"].(object); ok { // part=trends
		before, _ := d["before"].(object)
		shortStat(now)
		shortStat(before)
		if before["no_jobs"] == true {
			drop(before, "no_jobs")
			before["not_complete"] = "the data starts at " + text(d["data_from"])
		}
		for _, x := range rows(d["daily"]) {
			shortStat(x)
			drop(x, "infra_failed", "failed", "spot_vms", "preempted") // the percent is there
		}
		return nil
	}
	if len(rows(d["causes"])) > 0 {
		addNote(d, "causes, change_usd and before compare "+text(d["from"])+" to "+text(d["to"])+" with the same number of days before it. For one week against the week before, use since=7d.")
	}
	if days := rows(d["daily"]); len(days) > 8 && d["by"] != "day" {
		drop(d, "daily")
		return []string{"the cost of each day: by=day"}
	}
	return nil
}

// shortFindings makes a list: get_finding has one finding with the evidence
// and the steps. The largest saving is first.
func shortFindings(d, _ object) []string {
	l := rows(d["findings"])
	if len(l) == 0 {
		return nil
	}
	saving := func(o object) float64 { s, _ := o["saving"].(object); return number(s["usd_30d"]) }
	slices.SortStableFunc(l, func(a, b object) int { return cmp.Compare(saving(b), saving(a)) })
	out := make([]any, 0, len(l))
	for _, f := range l {
		advice, _ := f["advice"].(object)
		change, _ := f["change"].(object)
		s, _ := f["saving"].(object)
		drop(s, "method")
		if s["basis"] == "no_data" { // 0 is then not a saving of 0
			drop(s, "usd_30d", "minutes_30d")
		}
		x := object{"id": f["id"], "rule": f["rule"], "scope": f["scope"], "title": cmp.Or(text(advice["headline"]), text(f["title"])),
			"change": cutText(text(change["text"]), 160), "saving": s, "confidence": f["confidence"], "status": f["status"]}
		if f["active"] == false {
			x["active"] = false
		}
		if m := f["marker"]; m != nil {
			x["marker"] = m
		}
		out = append(out, x)
	}
	d["findings"] = out
	return []string{"the evidence, the effect and the steps of each finding: get_finding"}
}

// cutText cuts a text at n characters.
func cutText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

func shortFacts(d, _ object) []string {
	for _, j := range rows(d["jobs"]) {
		drop(j, "phases_ms", "run_id")
		if j["complete"] == true {
			drop(j, "complete")
		}
		if number(j["attempt"]) == 1 {
			drop(j, "attempt")
		}
	}
	if l := rows(d["jobs"]); len(l) > 0 {
		if same := sameInAll(l, "repo", "workflow", "job_name", "machine_type", "zone", "spot", "vcpus", "mem_total_mb", "labels"); len(same) > 0 {
			d["same_in_all_jobs"] = same
		}
		return []string{"the start phases of each job: get_job"}
	}
	d["note"] = "No job of the period has these names. workflow and job must be the full names: list_jobs shows them."
	return nil
}

// sameInAll moves the values that all rows have from the rows to one object.
func sameInAll(l []object, keys ...string) object {
	same := object{}
	for _, k := range keys {
		v := l[0][k]
		if len(l) < 2 || v == nil || slices.ContainsFunc(l, func(o object) bool { return o[k] != v }) {
			continue
		}
		same[k] = v
		for _, o := range l {
			drop(o, k)
		}
	}
	return same
}

// shortMarker tells how to undo "measure from here": the numbers have few
// data after it, and a person did not always want that.
func shortMarker(d, _ object) []string {
	if m, _ := d["marker"].(object); d["added"] == true && m["measure"] == true {
		d["to_keep_the_old_numbers"] = "change_marker do=measure measure=false id=" + text(m["id"])
	}
	return nil
}

// shortOperations says in words that a re-run is possible: the API says it
// with an empty "why".
func shortOperations(d, _ object) []string {
	if number(d["failed_count"]) > 0 && text(d["why"]) == "" {
		d["can_run_again"] = true
	}
	return nil
}
