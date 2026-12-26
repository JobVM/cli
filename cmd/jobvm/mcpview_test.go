// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
)

// viewCases are results of the tools with the keys of the console API.
var viewCases = map[string]struct {
	args, env, answer string
	charts, tables    int
}{
	"cost": {`{"days":7}`, `{"data":{"from":"2026-12-01","to":"2026-12-07","days":7,"by":"workflow","total":{"key":"total","usd":120.5,"jobs":100,"vm_hours":80,"change_usd":20.5,"before":{"usd":100,"jobs":90}},
 "today":{"usd":1,"jobs":1},"causes":[{"key":"ci.yml","usd":90,"jobs":70,"change_usd":18,"why":"more jobs"}],"groups":[{"key":"ci.yml","usd":90,"jobs":70,"change_usd":18},{"key":"<img src=x>","usd":30.5,"jobs":30}],"groups_total":3,
 "daily":[{"day":"2026-12-06","usd":10,"jobs":9},{"day":"2026-12-07","no_data":true},{"day":"2026-12-08","usd":1,"open":true}],"spend":{"state":"warning"},"not_in_estimate":["disks","network"]}}`,
		"120.50 USD for 100 jobs. That is 20.50 USD more than in the period before.", 2, 2},
	"cost not known": {`{}`, `{"data":{"days":7,"errors":["HTTP 403"],"total":{"usd":0,"jobs":0},"groups":[],"daily":[]}}`, "The cost is not known.", 0, 0},
	"trends": {`{"days":14,"part":"trends"}`, `{"data":{"days":14,"now":{"jobs":50,"started":50,"start_p50_seconds":21,"start_p95_seconds":60,"ran":50,"run_p50_seconds":240,"failed_percent":4},"before":{"no_failures":true},
 "daily":[{"day":"2026-12-06","jobs":25,"started":25,"start_p50_seconds":20,"start_p95_seconds":50,"ran":25,"run_p50_seconds":200,"run_p95_seconds":400,"failed_percent":4},{"day":"2026-12-07","open":true}]}}`,
		"Half of the jobs started in 21 s or less; before it was not known.", 3, 0},
	"fleet": {`{}`, `{"data":{"read_at":"2026-12-07T12:00:00Z","install":{"vms":10,"max_vms":10,"full":true},"fleets":[{"name":"gpu","vms":1,"max_vms":2}],"jobs_waiting":1,"longest_wait":{"job_id":77,"fleet":"gpu"},
 "vms":[{"repo":"acme/api","job":"test","zone":"us-central1-a","machine_type":"n2d-standard-2","provisioning":"spot","state":"Runs","created":"2026-12-07T11:55:00Z"},{"zone":"us-central1-b","machine_type":"n2d-standard-2","provisioning":"spot","state":"Runs","repository_not_shown":true}],"warm_pools":[{"name":"p","ready":1,"size_now":2}]}}`,
		"The install is full. 10 of 10 places are in use. 1 job waits for a place. The longest wait: job 77, fleet gpu.", 1, 2},
	"fleet not known": {`{}`, `{"data":{"error":"HTTP 403","next_step":"Look at the check gcp.vms.","install":null,"fleets":[],"vms":[]}}`, "The list of the VMs is not known.", 0, 0},
	"jobs": {`{"view":"failed","since":"24h"}`, `{"data":{"view":"failed","since":"24h","counts":{"waiting":2,"running":1,"failed":3,"slow":0,"all":9},"at_least":["failed"],"total":3,
 "jobs":[{"job_id":"1","repo":"acme/api","name":"test","result":"Failed","why":"The memory was full.","start_ms":21000,"run_ms":240000},{"job_id":"2","repo":"acme/api","name":"lint","result":"Failed","run_ms":60000}]}}`,
		"at least 3 failed, 2 wait, 1 run. The period has 9 jobs.", 1, 1},
	"job": {`{"id":"1"}`, `{"data":{"job_id":"1","state":"failed","result":"Failed after 4 min.","failed":true,"cause":"The memory was full.","next_step":"Take a VM with more memory.","name":"test","repo":"acme/api",
 "numbers":[{"name":"Run time","value":"4 min"}],"phases":[{"phase":"vm_boot","ms":12000},{"phase":"job","ms":240000}],"steps":[{"name":"go test","time":"3 min","exit_code":"137","memory_peak_mib":7900,"longest":true}]}}`,
		"Failed after 4 min. The memory was full.", 1, 2},
	"job with usual": {`{"id":"1"}`, `{"data":{"job_id":"1","state":"done","result":"Passed","repo":"acme/api","usual":[{"name":"run_ms","value":240000,"usual":100000,"runs":9,"higher":true}],"same_error":2,"same_error_days":14}}`,
		"Passed", 0, 2},
	"repos": {`{"part":"list"}`, `{"data":{"days":7,"cost":{"from":"2026-12-17","to":"2026-12-23"},"repos":[{"repo":"acme/api","jobs":9,"failed":1,"run_ms":60000,"cost_usd":1.5},{"repo":"acme/web","jobs":8,"failed":3}]}}`,
		"acme/web has the most failures: 3 of 8 jobs.", 1, 1},
	"repo": {`{"part":"one","repo":"acme/web"}`, `{"data":{"days":7,"cost":{"missing":"HTTP 403"},"repo":"acme/web","jobs":8,"failed":3,"causes":{"job":2,"vm_size":1},"workflows":[{"workflow":"ci","jobs":8,"failed":3}],"frequent_errors":[{"error_sig":"00000000000000a1","jobs":2}]}}`,
		"3 of 8 jobs failed. Causes: VM size 1, job 2.", 0, 2},
	"findings": {`{}`, `{"truncated":true,"data":{"total":3,"findings":[{"id":"f-1","title":"Use a smaller VM","status":"new","saving":{"usd_30d":42,"basis":"measured"},"scope":{"repo":"acme/api"}},{"id":"f-2","title":"Add a cache","saving":{"usd_30d":0,"basis":"no_data"}}]}}`,
		"3 findings. The largest saving is 42.00 USD in 30 days.", 1, 1},
	"finding": {`{"id":"f-1"}`, `{"suspicious_content":true,"data":{"finding":{"id":"f-1","title":"Use a smaller VM","detail":"The memory peak is 2 GiB.","evidence":[{"name":"mem_p95","value":2048,"unit":"MB"}],"saving":{"usd_30d":42}},"proposals":[]}}`,
		"Use a smaller VM", 0, 1},
	"job times": {`{"repo":"acme/api"}`, `{"data":{"truncated":false,"jobs":[{"job_id":"1","job_name":"test","ended":"2026-12-05T10:00:00Z","job_ms":240000,"queue_ms":20000},{"job_id":"2","job_name":"test","ended":"2026-12-07T10:00:00Z","job_ms":300000}]}}`,
		"2 jobs: the median run time is 5 min, and the median wait time is 20 s.", 1, 1},
	"doctor": {`{}`, `{"data":{"summary":{"pass":3,"fail":1},"next_step":"Correct gcp.x","checks":[{"id":"gcp.y","title":"Y","status":"PASS","reason":"ok"},{"id":"gcp.x","title":"X","status":"FAIL","reason":"no","fix":"do"}]}}`,
		"1 check failed.", 0, 1},
	"doctor items": {`{"part":"checks"}`, `{"data":{"summary":{"warn":1},"checks":[{"id":"gcp.q","status":"WARN","reason":"long","headline":"1 quota is small","impact":"Jobs can wait.","items":[{"name":"Disks","where":"us-central1","now":"500","want":"900","problem":"Full."}],"steps":["Ask.","Wait."]}]}}`,
		"No check failed. 1 check gave a warning.", 0, 2},
}

// The app shows the short form of a check. A result of an older controller
// has the reason and the fix only.
func TestDoctorViewShortForm(t *testing.T) {
	rows := func(name string) [][]string {
		var out [][]string
		for _, tb := range viewOf("get_health", json.RawMessage(viewCases[name].args), json.RawMessage(viewCases[name].env)).Tables {
			out = append(out, tb.Rows[0])
		}
		return out
	}
	if got := rows("doctor items"); !reflect.DeepEqual(got, [][]string{{"WARN", "gcp.q", "1 quota is small", "Jobs can wait.", "1. Ask.\n2. Wait."}, {"gcp.q", "Disks", "us-central1", "500", "900", "Full."}}) {
		t.Errorf("%q", got)
	}
	if got := rows("doctor")[0]; got[0] != "FAIL" || got[2] != "no" || got[4] != "Do" {
		t.Errorf("%q", got)
	}
}

var numRE = regexp.MustCompile(`\d+(\.\d+)?`)

func TestMCPViews(t *testing.T) {
	for name, x := range viewCases {
		v := viewOf("tool", json.RawMessage(x.args), json.RawMessage(x.env))
		if v == nil {
			t.Errorf("%s: no view", name)
			continue
		}
		if v.Answer != x.answer || len(v.Charts) != x.charts || len(v.Tables) != x.tables || v.Title == "" {
			b, _ := json.MarshalIndent(v, "", " ")
			t.Errorf("%s: answer %q, %d charts, %d tables\n%s", name, v.Answer, len(v.Charts), len(v.Tables), b)
		}
		for _, c := range v.Charts {
			for _, s := range c.Series {
				if len(s.Y) != len(c.X) {
					t.Errorf("%s: chart %q has %d names and %d values", name, c.Title, len(c.X), len(s.Y))
				}
			}
		}
		for _, tb := range v.Tables {
			for _, r := range tb.Rows {
				if len(r) != len(tb.Cols) {
					t.Errorf("%s: table %q: a row has %d cells, not %d", name, tb.Title, len(r), len(tb.Cols))
				}
			}
		}
	}
	// A result that no builder knows, and one with a wrong type.
	for _, env := range []string{`{"data":{"x":[{"a":1}]}}`, `{"data":null}`, `[]`, `{"data":{"total":"x","daily":1,"groups":2}}`} {
		if v := viewOf("tool", nil, json.RawMessage(env)); v != nil {
			t.Errorf("%s: %v", env, v)
		}
	}
	v := viewOf("get_cost", json.RawMessage(viewCases["cost"].args), json.RawMessage(viewCases["cost"].env))
	if v.Charts[0].Series[0].Y[1] != nil || len(v.Charts[0].Marks) != 1 || v.Tables[1].More != 1 || v.Tone != "warning" {
		t.Errorf("cost view %+v", v)
	}
	if len(v.Ranges) != 3 || !v.Ranges[0].On || v.Ranges[2].Args["days"] != 30 {
		t.Errorf("ranges %v", v.Ranges)
	}
}

// Each number of the answer is in the result: the view does not calculate a
// new fact, except a text form of the same value.
func TestMCPViewKeepsTheTextResult(t *testing.T) {
	s := &mcpServer{Version: "test", Ext: &mcpExt{}, Call: nil}
	x := viewCases["cost"]
	s.Call = func(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(x.env), nil
	}
	apps := mcpRequest{Modern: true, Version: mcpModern, Exts: map[string]json.RawMessage{extApps: json.RawMessage(`{"mimeTypes":["` + appMime + `"]}`)}}
	with, _ := s.callTool(t.Context(), apps, "get_cost", json.RawMessage(x.args))
	without, _ := s.callTool(t.Context(), mcpRequest{Modern: true, Version: mcpModern}, "get_cost", json.RawMessage(x.args))
	if with["_meta"] == nil || without["_meta"] != nil {
		t.Fatalf("the view is only for a client with Apps: %v, %v", with["_meta"], without["_meta"])
	}
	text := func(r map[string]any) string { return r["content"].([]map[string]any)[0]["text"].(string) }
	if text(with) != text(without) || text(with) != string(shortAnswer("get_cost", json.RawMessage(x.args), json.RawMessage(x.env))) {
		t.Error("the text result must be the same for each client")
	}
	for _, n := range numRE.FindAllString(x.answer, -1) {
		if !strings.Contains(x.env, strings.TrimSuffix(strings.TrimRight(n, "0"), ".")) {
			t.Errorf("the number %s of the answer is not in the result", n)
		}
	}
}

// A failed read tells the cause and the next step, not the text of the error.
func TestViewFailures(t *testing.T) {
	v := viewSpec{}
	periodRead{Errors: []string{"HTTP 403: x"}, Failures: []consoleapi.Failure{{Text: "The controller has no permission.", Permission: "logging.logEntries.list", Next: "Run terraform apply."}}}.add(&v)
	if want := "A read failed, so these values are not known: The controller has no permission. Missing permission: logging.logEntries.list. Run terraform apply."; len(v.Notes) != 1 || v.Notes[0] != want || v.Tone != "warning" {
		t.Errorf("%+v", v)
	}
}

// The views of the findings have the headline and the steps of the advice.
func TestFindingViewAdvice(t *testing.T) {
	r := optimizewire.Record{Finding: optimizewire.Finding{ID: "f-1", Kind: "runner_idle", Title: "9 VMs ran without a job (runner_idle)",
		Evidence: []optimizewire.Evidence{{Name: "vms", Value: 9}}, Saving: optimizewire.Saving{Basis: "measured", USD30d: 0.01}}}
	r.Advise()
	b, err := json.Marshal(optimizewire.FindingDetail{Record: r})
	if err != nil {
		t.Fatal(err)
	}
	v, err := findingView(b, nil)
	if err != nil || v.Answer != "9 VMs waited and got no job" || len(v.Tables) != 2 || v.Tables[0].Title != "What to do" || len(v.Tables[0].Rows) != 2 {
		t.Errorf("finding: %v %+v", err, v)
	}
	if b, err = json.Marshal(optimizewire.FindingList{Total: 1, Findings: []optimizewire.Record{r}}); err != nil {
		t.Fatal(err)
	}
	if v, err = findingsView(b, nil); err != nil || v.Tables[0].Rows[0][0] != "9 VMs waited and got no job" || !strings.Contains(strings.Join(v.Notes, " "), "1 small finding") {
		t.Errorf("findings: %v %+v", err, v)
	}
}

// The other periods of a view are only those with complete numbers.
func TestViewPeriods(t *testing.T) {
	p := periodRead{Days: 20, Since: "30d", Covers: "20 days", Periods: []string{"7d", "14d"}}
	got := ""
	for _, r := range p.ranges(map[string]any{"part": "report", "days": 30}) {
		got += fmt.Sprintf("%s %v %v %v; ", r.Label, r.Args["since"], r.Args["days"], r.On)
	}
	if want := "7 days 7d <nil> false; 14 days 14d <nil> false; 20 days 30d <nil> true; "; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
