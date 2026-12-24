// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// usageShard is a state object of the job counter with n jobs.
func usageShard(n int) map[string]any { return map[string]any{"jobs": n, "recent": []string{"j1"}} }

func TestJobUsageNoLimit(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("usage/production/2026-11/00"), usageShard(30))
	f.set("GET", stateURL("usage/production/2026-11/07"), usageShard(12))
	f.set("GET", stateURL("usage/production/2026-10/31"), usageShard(60_000))
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Pass, "42 jobs in 2026-11 (UTC); no limit set")
	want(t, r, provider.Pass, "2026-10: 60000 jobs")
	want(t, r, provider.Pass, "2026-09: 0 jobs")
	want(t, r, provider.Pass, "tier for the peak month 2026-10 (60000 jobs): up to 200,000 jobs per month")
	if len(r.Details) != 5 {
		t.Errorf("details %q", r.Details)
	}
	// The check only reads. With no list of the bucket (here HTTP 404):
	// 3 months of 32 shards and 32 lanes.
	n := 0
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("call %s", call)
		}
		if strings.Contains(call, "usage%2F") && strings.Contains(call, "alt=media") {
			n++
		}
	}
	if n != 3*64 {
		t.Errorf("%d state reads, want 192", n)
	}
}

// With the right to list the bucket, the check reads only the objects that
// exist. The list has pages.
func TestJobUsageList(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("usage/production/2026-11/00"), usageShard(30))
	f.set("GET", stateURL("usage/production/2026-10/l31"), usageShard(5))
	list := storageAPI + "b/ab/o?fields=items%2Fname%2CnextPageToken&maxResults=1000"
	const prefix = "&prefix=state%2Fusage%2Fproduction%2F"
	f.set("GET", list+prefix, map[string]any{"nextPageToken": "x/y", "items": []any{map[string]any{"name": "state/usage/production/2026-11/00.json"}}})
	f.set("GET", list+"&pageToken=x%2Fy"+prefix, map[string]any{"items": []any{
		map[string]any{"name": "state/usage/production/2026-10/l31.json"}, map[string]any{"name": "state/usage/production/2026-10/o31.json"}}})
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Pass, "30 jobs in 2026-11 (UTC); no limit set")
	want(t, r, provider.Pass, "2026-10: 5 jobs")
	n := 0
	for _, call := range f.calls {
		if strings.Contains(call, "usage%2F") && strings.Contains(call, "alt=media") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d state reads, want 2", n)
	}
}

// The list has a count that the read does not find: the check warns, also
// when the count is under the limit.
func TestJobUsageIncomplete(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_JOB_LIMIT_MONTHLY", "100"))
	f.set("GET", stateURL("usage/production/2026-11/00"), usageShard(30))
	f.set("GET", storageAPI+"b/ab/o?fields=items%2Fname%2CnextPageToken&maxResults=1000&prefix=state%2Fusage%2Fproduction%2F", map[string]any{"items": []any{
		map[string]any{"name": "state/usage/production/2026-11/00.json"}, map[string]any{"name": "state/usage/production/2026-11/01.json"}}})
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Warn, "30 of 100 jobs in 2026-11 (UTC): 30.0% of the limit; the count is incomplete for 2026-11")
	want(t, r, provider.Warn, "2026-11: 30 jobs (incomplete)")
	if !strings.Contains(r.Fix, "again") {
		t.Errorf("fix %q", r.Fix)
	}
}

// The state store of jobvm usage lists with the same call.
func TestGCSStateListKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/storage/v1/b/bkt/o" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if q.Get("prefix") != "state/usage/byo/" {
			t.Errorf("prefix %q", q.Get("prefix"))
		}
		if q.Get("pageToken") == "" {
			fmt.Fprint(w, `{"nextPageToken":"2","items":[{"name":"state/usage/byo/2026-11/00.json"}]}`)
			return
		}
		fmt.Fprint(w, `{"items":[{"name":"state/usage/byo/2026-11/l01.json"}]}`)
	}))
	t.Cleanup(srv.Close)
	g := &GCSState{API: &HTTPAPI{Client: srv.Client(), Token: "tok"}, Bucket: "bkt", Prefix: "state/", Base: srv.URL}
	keys, err := g.ListKeys(context.Background(), "usage/byo/")
	if err != nil || !slices.Equal(keys, []string{"usage/byo/2026-11/00", "usage/byo/2026-11/l01"}) {
		t.Errorf("%q %v", keys, err)
	}
	g.Bucket = "other"
	if _, err := g.ListKeys(context.Background(), "usage/byo/"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("no error for HTTP 403: %v", err)
	}
}

func TestJobUsageLimit(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_JOB_LIMIT_MONTHLY", "100"), envKV("JOBVM_ENV", "byo"))
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(79))
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Pass, "79 of 100 jobs in 2026-11 (UTC): 79.0% of the limit")
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(80))
	r := runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Warn, "80 of 100 jobs in 2026-11 (UTC): 80.0% of the limit; 80% of the limit is reached")
	want(t, r, provider.Warn, "limit: 100 jobs per month (soft: it only warns)")
	f.set("GET", stateURL("usage/byo/2026-11/03"), usageShard(250))
	r = runCheck(t, c, "gcp.job-usage")
	want(t, r, provider.Warn, "250.0% of the limit; the limit is reached")
	if !strings.Contains(r.Fix, "jobs still run") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestJobUsageNeverFails(t *testing.T) {
	// No state bucket.
	_, c := poolChecker(t)
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "no JOBVM_STATE_BUCKET")
	// A read error is a warning, not a failure.
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("usage/production/2026-11/00"), &HTTPError{Code: 500, Msg: "boom"})
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "job usage state")
	f.set("GET", stateURL("usage/production/2026-11/00"), &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Skip, "no permission")
	// A bad limit value.
	_, c = poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_JOB_LIMIT_MONTHLY", "lots"))
	want(t, runCheck(t, c, "gcp.job-usage"), provider.Warn, "JOBVM_JOB_LIMIT_MONTHLY")
}
