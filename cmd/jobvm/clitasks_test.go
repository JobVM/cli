// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/provider"
)

// runAPI runs a command against a console that answers with data. It returns
// the output, the text of stderr and the query of the request.
func runAPI(t *testing.T, data any, args ...string) (out, errOut, query string, code int, err error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		writeJSONTest(w, 200, map[string]any{"data": data})
	}))
	defer srv.Close()
	oldT, oldE := optimizeTarget, stderr
	defer func() { optimizeTarget, stderr = oldT, oldE }()
	var e, o bytes.Buffer
	stderr = &e
	optimizeTarget = func(context.Context, common, string) (*consoleAPI, error) {
		return &consoleAPI{Base: srv.URL, Token: fakeToken, HTTP: srv.Client()}, nil
	}
	code, err = run(context.Background(), append(args, "--project", "acme-ci-123"), &o)
	return o.String(), e.String(), query, code, err
}

// TestJSONPartOfList: a script must see that the JSON data has only a part.
func TestJSONPartOfList(t *testing.T) {
	jobs := consoleapi.Jobs{Total: 62, Jobs: make([]consoleapi.JobRow, 50)}
	out, e, _, _, err := runAPI(t, jobs, "jobs", "--json")
	if err != nil || !strings.Contains(e, "50 of 62 jobs. The next ones: --offset 50.") || strings.Contains(out, "next ones") || !strings.Contains(out, `"total": 62`) {
		t.Errorf("%v\nstderr %q", err, e)
	}
	jobs.Total = 50
	if _, e, _, _, _ := runAPI(t, jobs, "jobs", "--json"); e != "" {
		t.Errorf("a full list has a note: %q", e)
	}
	if h := cliHelp(t, []string{"jobs", "-h"}); !strings.Contains(h, "jq .total") || !strings.Contains(h, "--since today") {
		t.Error("the help of jobs has no example of .total or today")
	}
}

// TestSinceDay: today and yesterday are UTC days.
func TestSinceDay(t *testing.T) {
	at := time.Date(2026, 1, 1, 1, 0, 0, 0, time.FixedZone("", 2*3600)) // 31 December in UTC
	for in, want := range map[string]string{
		"--view failed --since today --limit 5": "--view failed --from 2025-12-31 --to 2025-12-31 --limit 5",
		"-since=yesterday":                      "--from 2025-12-30 --to 2025-12-30",
		"--since 7d":                            "--since 7d",
		"--since":                               "--since",
	} {
		if got := strings.Join(sinceDay(strings.Fields(in), at), " "); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	_, _, q, code, err := runAPI(t, consoleapi.Jobs{}, "jobs", "--view", "failed", "--since", "today")
	if err != nil || code != 0 || !strings.Contains(q, "from=20") || !strings.Contains(q, "to=20") || strings.Contains(q, "since") {
		t.Errorf("%d %v %s", code, err, q)
	}
}

// TestWrongWords: a wrong flag, a value without its flag, and a repository
// that JobVM does not know.
func TestWrongWords(t *testing.T) {
	for want, args := range map[string][]string{
		"not defined: -veiw (did you mean --view?)": {"jobs", "--veiw", "failed"},
		"not defined: -xyzzy. For the flags":        {"jobs", "--xyzzy"},
		"Did you mean --view failed?":               {"jobs", "failed"},
		"Did you mean --kind config?":               {"audit", "config"},
	} {
		if _, _, _, code, err := runAPI(t, consoleapi.Jobs{}, args...); code != 2 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %d %v", args, code, err)
		}
	}
	const hint = "Is the name of the repository correct?"
	if out, _, _, _, _ := runAPI(t, consoleapi.Jobs{}, "jobs", "--repo", "acme/wrong"); !strings.Contains(out, hint) || !strings.Contains(out, "jobvm repos --project acme-ci-123") {
		t.Errorf("no hint for a wrong repository:\n%s", out)
	}
	if out, _, _, _, _ := runAPI(t, consoleapi.Jobs{}, "jobs"); strings.Contains(out, hint) {
		t.Error("the hint without --repo")
	}
}

// TestOverviewText: the overview does not name a flag that it does not have,
// tells what the start time is, and tells when it has only a part of the jobs.
func TestOverviewText(t *testing.T) {
	var items []provider.Item
	for range 10 {
		items = append(items, provider.Item{Name: "N2D", Now: "9", Want: "20"})
	}
	n, p := func(v int) *int { return &v }, func(v int64) *int64 { return &v }
	r := consoleapi.Overview{Checks: map[string]int{"FAIL": 1}, Problems: []core.Report{{Result: provider.Result{Status: provider.Warn, Headline: "h", Items: items}, ID: "gcp.x"}},
		Todo:   []consoleapi.TodoLine{{Kind: "stops_jobs", TodoCheck: consoleapi.TodoCheck{ID: "gcp.x", Status: "WARN", Text: "h"}}},
		Saving: &consoleapi.WeekSaving{Title: "Use cpu=2", Text: "0.63 USD"},
		Days:   []consoleapi.Day{{Day: "2026-12-24", Jobs: n(3479), Passed: n(1), Failed: n(1), Started: n(1263), StartP50MS: p(1000), StartP95MS: p(385_000)}, {Day: "2026-12-25", Jobs: n(10), Started: n(10)}}}
	out, _, _, code, err := runAPI(t, r, "overview")
	if err != nil || code != 0 {
		t.Fatal(code, err)
	}
	if !strings.Contains(out, "What to do now:\n Stops jobs, or can stop jobs:\n  WARN gcp.x: h") || !strings.Contains(out, "Largest saving: Use cpu=2, about 0.63 USD in 30 days.") {
		t.Errorf("what to do now:\n%s", out)
	}
	if strings.Contains(out, core.MoreRows) || !strings.Contains(out, "2 more rows: jobvm doctor --project acme-ci-123 -v shows all") {
		t.Errorf("the hint for more rows:\n%s", out)
	}
	if !strings.Contains(out, "2026-12-24: 1263 of 3479 jobs.") || !strings.Contains(out, startTimeText) || strings.Contains(out, "2026-12-25:") {
		t.Errorf("the start time:\n%s", out)
	}
	if h := cliHelp(t, []string{"overview", "-h"}); !strings.Contains(h, "also when a check has FAIL") || strings.Contains(h, exitCodes) {
		t.Errorf("the exit codes:\n%s", h)
	}
}

// TestOverviewShowsEachFail: the command prints the list, also a check whose steps
// are not in Problems. An older controller sends only Problems.
func TestOverviewShowsEachFail(t *testing.T) {
	r := consoleapi.Overview{Checks: map[string]int{"FAIL": 2, "WARN": 7}}
	todo := func(kind, id, status string, same ...consoleapi.TodoCheck) {
		r.Todo = append(r.Todo, consoleapi.TodoLine{Kind: kind, TodoCheck: consoleapi.TodoCheck{ID: id, Status: status, Text: "text " + id}, Impact: "impact " + id, Same: same})
	}
	todo("stops_jobs", "gcp.provisioning", "FAIL")
	todo("stops_jobs", "gcp.run", "FAIL")
	todo("costs", "gcp.quota", "WARN", consoleapi.TodoCheck{ID: "gcp.quota-view", Status: "WARN", Text: "v"}, consoleapi.TodoCheck{ID: "gcp.quota-headroom", Status: "WARN", Text: "h"})
	r.Problems = []core.Report{{ID: "gcp.provisioning", Result: provider.Result{Status: provider.Fail, Headline: "text gcp.provisioning", Fix: "do it"}}}
	out, _, _, _, err := runAPI(t, r, "overview")
	if want := "What to do now:\n Stops jobs, or can stop jobs:\n  FAIL gcp.provisioning: text gcp.provisioning\n"; err != nil || !strings.Contains(out, want) || !strings.Contains(out, "What to do: Do it") ||
		!strings.Contains(out, "  FAIL gcp.run: text gcp.run\n    For your jobs: impact gcp.run\n Costs time or money, or is a risk:\n  WARN gcp.quota: ") ||
		!strings.Contains(out, "  WARN gcp.quota-view: v\n  WARN gcp.quota-headroom: h\n  and 4 more.") {
		t.Errorf("%v\n%s", err, out)
	}
	r.Checks["FAIL"] = 4
	if out, _, _, _, err = runAPI(t, r, "overview"); err != nil || !strings.Contains(out, "  and 6 more, 2 of them FAIL.") {
		t.Errorf("hidden FAIL checks: %v\n%s", err, out)
	}
	r.Checks["FAIL"], r.Todo = 2, nil
	if out, _, _, _, err = runAPI(t, r, "overview"); err != nil || strings.Contains(out, "What to do now") || !strings.Contains(out, "  FAIL gcp.provisioning: text") || !strings.Contains(out, "  and 8 more, 1 of them FAIL.") {
		t.Errorf("an older controller: %v\n%s", err, out)
	}
}

func TestTrendsPartOfJobs(t *testing.T) {
	r := consoleapi.TrendReport{Now: consoleapi.TrendStat{Jobs: 13678, Started: 752, Ran: 752, StartP95Seconds: 41}}
	out, _, _, _, err := runAPI(t, r, "trends")
	if err != nil || strings.Count(out, "this period: 752 of 13678 jobs") != 2 || !strings.Contains(out, "start time is not known for all jobs") {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestSameErrorCommand: the command gives the jobs of the number before it.
func TestSameErrorCommand(t *testing.T) {
	var b strings.Builder
	printJob(&b, common{project: "acme-ci-123", provider: "gcp"}, consoleapi.Job{JobID: "1", Repo: "acme/web", SameError: 9, SameDays: 14, ErrorSig: "00000000000000aa"})
	for _, w := range []string{"9 other jobs of this repository", "--since 14d", "--repo acme/web", "--error 00000000000000aa", "--project acme-ci-123"} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("no %q in\n%s", w, b.String())
		}
	}
	b.Reset()
	printJob(&b, common{project: "acme-ci-123", provider: "gcp"}, consoleapi.Job{JobID: "1", Repo: "acme/web", SameError: 1, SameDays: 14, ErrorSig: "a; touch 'x' $(id)"})
	if w := `--error 'a; touch '\''x'\'' $(id)'`; !strings.Contains(b.String(), w) {
		t.Errorf("no %q in\n%s", w, b.String())
	}
}

func TestAuditText(t *testing.T) {
	a := consoleapi.Audit{Read: consoleapi.Read{Refreshing: true}, Days: 7, Since: "7d", Total: 1, DeployCommand: "gcloud logging read x",
		Rows: []consoleapi.AuditRow{{At: time.Now(), Kind: "config", What: "Settings changed", Who: "a deployment"}}}
	out, _, q, _, err := runAPI(t, a, "audit", "--since", "7d")
	if err != nil || !strings.Contains(q, "since=7d") || !strings.Contains(out, "last 7 days") || !strings.Contains(out, "with your own account:\n  gcloud logging read x") {
		t.Errorf("%v %s\n%s", err, q, out)
	}
	if i := strings.Index(out, "Note: the data is from"); i < 0 || i > strings.Index(out, "TIME (UTC)") {
		t.Errorf("the note about the old data is not before the table:\n%s", out)
	}
	a.Rows[0].Kind = "mode"
	if out, _, _, _, _ := runAPI(t, a, "audit"); strings.Contains(out, "gcloud") {
		t.Error("the command for a deployment without a deployment")
	}
}

func TestControlWords(t *testing.T) {
	var b bytes.Buffer
	_, _ = run(context.Background(), []string{"control", "-h"}, &b)
	for _, w := range []string{"Stop all new jobs", "Start them again (resume)", "set-mode active --reason"} {
		if !strings.Contains(b.String(), w) {
			t.Errorf("no %q in the help of control", w)
		}
	}
	b.Reset()
	_, _ = run(context.Background(), []string{"help"}, &b)
	if !strings.Contains(b.String(), "pause, drain or resume") {
		t.Error("the word resume is not in the help")
	}
}

// TestOptimizeCutList: the hint for a list with only a part of the findings
// helps, and the total tells that it is of this part.
func TestOptimizeCutList(t *testing.T) {
	rep := optimizeReport{Total: 391, Truncated: true}
	for range 50 {
		rep.Findings = append(rep.Findings, optimizewire.Record{Finding: optimizewire.Finding{Saving: optimizewire.Saving{USD30d: 1}}, Status: optimizewire.StatusNew, Active: true})
	}
	var b strings.Builder
	printOptimize(&b, common{}, rep, false)
	if s := b.String(); !strings.Contains(s, "--repo OWNER/REPO, or --sort usd") || strings.Contains(s, "--status") || !strings.Contains(s, "50 open findings of the 50 in this list (391 match): about 50") {
		t.Error(s)
	}
	if _, _, _, code, err := runAPI(t, nil, "optimize", "--sort", "size"); code != 2 || err == nil || !strings.Contains(err.Error(), "want usd") {
		t.Errorf("%d %v", code, err)
	}
}
