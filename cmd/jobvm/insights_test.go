// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/insights"
	"github.com/jobvm/cli/internal/optimizewire"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

type stubInsightsBQ struct {
	projects []string
	queries  []insights.Query
	res      map[string]insights.Result
	err      error
}

func (s *stubInsightsBQ) Query(_ context.Context, project string, q insights.Query) (insights.Result, error) {
	s.projects = append(s.projects, project)
	s.queries = append(s.queries, q)
	if s.err != nil {
		return insights.Result{}, s.err
	}
	return s.res[q.Name], nil
}

func TestInsightsCmdViews(t *testing.T) {
	oldBQ, oldNow := newInsightsBQ, insightsNow
	t.Cleanup(func() { newInsightsBQ, insightsNow = oldBQ, oldNow })
	insightsNow = func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) }
	t.Setenv("JOBVM_INSIGHTS_DATASET", "")

	stub := &stubInsightsBQ{
		res: map[string]insights.Result{
			insights.ViewDailyRollup: {
				BytesBilled: 10 << 20,
				Rows: []insights.Row{{
					"repo": "acme/web", "workflow": "ci", "job_name": "test",
					"jobs": "20", "successes": "18", "failures": "2",
					"job_minutes": "40", "est_usd": "1.00", "github_usd": "3.00",
					"failed_est_usd": "0.10", "flaky_attempts": "2", "flaky_wait_minutes": "10", "flaky_est_usd": "0.50",
				}},
			},
			insights.ViewRegressions: {
				BytesBilled: 10 << 20,
				Rows: []insights.Row{{
					"repo": "acme/web", "workflow": "ci", "job_name": "test",
					"metric": "job_s", "base_n": "10", "base_median": "60", "recent_n": "5", "recent_median": "120",
					"change": "60", "change_share": "1.0", "minutes_30d": "50",
				}},
			},
		},
	}
	newInsightsBQ = func(context.Context, string) (insights.BigQuery, error) { return stub, nil }

	// Default dataset converts hyphens in --name to underscores.
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"insights", "--project", "acme-ci", "--name", "my-ci", "--since", "15d", "--limit", "2"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("views text: code=%d err=%v", code, err)
	}
	if len(stub.queries) != 2 || stub.projects[0] != "acme-ci" || !strings.Contains(stub.queries[0].SQL, "`acme-ci.my_ci_insights.daily_rollup`") {
		t.Fatalf("unexpected queries: projects=%v queries=%+v", stub.projects, stub.queries)
	}
	txt := out.String()
	for _, want := range []string{"install my-ci (dataset acme-ci.my_ci_insights)", "regression", "flaky", "Showing 2 of 3 ranked items"} {
		if !strings.Contains(txt, want) {
			t.Errorf("text missing %q:\n%s", want, txt)
		}
	}

	// Custom dataset + --repo + --kind + --json.
	out.Reset()
	code, err = run(context.Background(), []string{"insights", "--project", "acme-ci", "--dataset", "other.custom_ds", "--repo", "acme/web", "--kind", "flaky", "--json"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("views json: code=%d err=%v", code, err)
	}
	var rep insights.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Dataset != "other.custom_ds" || rep.Total != 1 || len(rep.Items) != 1 || rep.Items[0].Kind != insights.KindFlaky {
		t.Errorf("unexpected JSON report: %+v", rep)
	}

	// Friendly hints on 404 and 403.
	stub.err = &gcpdoctor.HTTPError{Code: http.StatusNotFound, Msg: "Not found: Dataset"}
	if code, err := run(context.Background(), []string{"insights", "--project", "acme-ci"}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "insights = true") {
		t.Errorf("404: code=%d err=%v", code, err)
	}
	stub.err = &gcpdoctor.HTTPError{Code: http.StatusForbidden, Msg: "Access Denied"}
	if code, err := run(context.Background(), []string{"insights", "--project", "acme-ci"}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "roles/bigquery.jobUser") {
		t.Errorf("403: code=%d err=%v", code, err)
	}
}

func TestInsightsCmdFindings(t *testing.T) {
	const secretTok = "super-secret-console-token"
	var gotQuery string
	status := http.StatusOK
	body := `{"source":"job_facts","since":"2026-11-29T00:00:00Z","until":"2026-12-16T00:00:00Z","jobs":12,"steps":30,"bytes_billed":10485760,"truncated":false,"findings":[{"id":"f-0123456789ab","rule":"rightsize","kind":"downsize","scope":{"repo":"acme/web","workflow":"ci","job":"build"},"title":"Smaller VM","detail":"Fits 4 vCPUs","evidence":[],"saving":{"usd_30d":12.5,"minutes_30d":0,"basis":"measured","method":"list"},"change":{"kind":"label","from":"cpu=8","to":"cpu=4","text":"set cpu=4"},"confidence":"high","metric":"job_s"}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/console/api/insights/findings" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
			return
		}
		gotQuery = r.URL.RawQuery
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	t.Setenv("JOBVM_CONSOLE_TOKEN", secretTok)
	t.Setenv("JOBVM_CONSOLE_URL", "")
	t.Setenv("JOBVM_PROJECT", "")

	// Direct --console-url + JOBVM_CONSOLE_TOKEN works without --project.
	var out bytes.Buffer
	code, err := run(context.Background(), []string{
		"insights", "--source", "findings", "--console-url", srv.URL,
		"--since", "30d", "--repo", "acme/web", "--rule", "rightsize", "--limit", "5",
	}, &out)
	if err != nil || code != 0 {
		t.Fatalf("findings text: code=%d err=%v", code, err)
	}
	for _, want := range []string{"days=30", "limit=5", "repo=acme%2Fweb", "rule=rightsize"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q missing %q", gotQuery, want)
		}
	}
	if strings.Contains(out.String(), secretTok) {
		t.Fatal("console token leaked to stdout")
	}
	for _, want := range []string{"Insights findings: install jobvm (source job_facts)", "Smaller VM", "acme/web / ci / build", "cpu=8 -> cpu=4", "10.0 MiB billed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text missing %q:\n%s", want, out.String())
		}
	}

	// JSON output and default 17d window.
	out.Reset()
	code, err = run(context.Background(), []string{"insights", "--source", "findings", "--console-url", srv.URL, "--json"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("findings json: code=%d err=%v", code, err)
	}
	if !strings.Contains(gotQuery, "days=17") || !strings.Contains(gotQuery, "limit=10") {
		t.Errorf("default query = %q", gotQuery)
	}
	var rep insightsFindingsReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Install != "jobvm" || rep.Source != optimizewire.SourceJobFacts || len(rep.Findings) != 1 {
		t.Errorf("unexpected json: %+v", rep)
	}

	// Off endpoint (404 not_found).
	status = http.StatusNotFound
	body = `{"error":{"code":"not_found","message":"insights findings are off"}}`
	if code, err := run(context.Background(), []string{"insights", "--source", "findings", "--console-url", srv.URL}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "insights_findings = true") {
		t.Errorf("off 404: code=%d err=%v", code, err)
	}

	// Plain 404 (console off).
	body = "404 page not found"
	if code, err := run(context.Background(), []string{"insights", "--source", "findings", "--console-url", srv.URL}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "enable_console = true") {
		t.Errorf("plain 404: code=%d err=%v", code, err)
	}

	// Unauthorized does not print token.
	t.Setenv("JOBVM_CONSOLE_TOKEN", "wrong-secret")
	if code, err := run(context.Background(), []string{"insights", "--source", "findings", "--console-url", srv.URL}, &out); code != 1 || err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("401: code=%d err=%v", code, err)
	}
}

func TestInsightsCmdValidation(t *testing.T) {
	t.Setenv("JOBVM_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("JOBVM_CONSOLE_URL", "")
	t.Setenv("JOBVM_CONSOLE_TOKEN", "")

	badCases := [][]string{
		{"insights"},
		{"insights", "extra"},
		{"insights", "--project", "proj-p", "--source", "bad"},
		{"insights", "--project", "proj-p", "--repo", "a/b", "--repo", "c/d"},
		{"insights", "--project", "proj-p", "--limit", "0"},
		{"insights", "--project", "proj-p", "--limit", "201"},
		{"insights", "--project", "proj-p", "--max", "0"},
		{"insights", "--project", "proj-p", "--max", "10001"},
		{"insights", "--project", "proj-p", "--rule", "rightsize"},
		{"insights", "--project", "proj-p", "--console-url", "https://example.com"},
		{"insights", "--project", "proj-p", "--kind", "nope"},
		{"insights", "--project", "proj-p", "--provider", "homelab"},
		{"insights", "--project", "proj-p", "--dataset", "bad"},
		{"insights", "--project", "proj-p", "--since", "4000d"},
		{"insights", "--project", "proj-p", "--source", "findings", "--dataset", "p.d"},
		{"insights", "--project", "proj-p", "--source", "findings", "--kind", "flaky"},
		{"insights", "--project", "proj-p", "--source", "findings", "--since", "91d"},
		{"insights", "--source", "findings"},
	}
	for _, args := range badCases {
		var out bytes.Buffer
		if code, err := run(context.Background(), args, &out); code != 2 || err == nil {
			t.Errorf("%v: code=%d err=%v, want code 2 error", args, code, err)
		}
	}
}
