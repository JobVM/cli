// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/insights"
)

func TestBigQueryClientPollPagesAndStats(t *testing.T) {
	var mu sync.Mutex
	var gotBody map[string]any
	gets := 0
	var gotJobStats bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/projects/acme-ci/queries":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobComplete":  false,
				"jobReference": map[string]string{"projectId": "acme-ci", "jobId": "job-1", "location": "US"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/projects/acme-ci/queries/job-1":
			gets++
			if r.URL.Query().Get("location") != "US" {
				t.Errorf("missing location: %s", r.URL.RawQuery)
			}
			if gets == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jobComplete":         true,
					"pageToken":           "tok-2",
					"totalBytesProcessed": "1024",
					"jobReference":        map[string]string{"projectId": "acme-ci", "jobId": "job-1", "location": "US"},
					"schema":              map[string]any{"fields": []map[string]string{{"name": "repo"}, {"name": "real"}}},
					"rows":                []map[string]any{{"f": []any{map[string]any{"v": "acme/web"}, map[string]any{"v": nil}}}},
				})
				return
			}
			if r.URL.Query().Get("pageToken") != "tok-2" {
				t.Errorf("missing pageToken: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobComplete":         true,
				"totalBytesProcessed": "2048",
				"rows":                []map[string]any{{"f": []any{map[string]any{"v": "acme/api"}, map[string]any{"v": "0"}}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/projects/acme-ci/jobs/job-1":
			gotJobStats = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statistics": map[string]any{"query": map[string]string{"totalBytesBilled": "10485760"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := &BigQueryClient{
		API:          &HTTPAPI{Client: srv.Client()},
		BaseURL:      srv.URL,
		PollInterval: time.Millisecond,
	}
	res, err := cl.Query(context.Background(), "acme-ci", insights.Query{
		Name:   "daily_rollup",
		SQL:    "SELECT repo, real FROM t",
		Params: []insights.Param{{Name: "repo", Type: "STRING", Value: ""}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !gotJobStats || gets != 2 {
		t.Fatalf("gets=%d gotJobStats=%v", gets, gotJobStats)
	}
	if gotBody["maximumBytesBilled"] != "53687091200" || gotBody["parameterMode"] != "NAMED" || gotBody["useLegacySql"] != false {
		t.Errorf("unexpected request body: %+v", gotBody)
	}
	labels, _ := gotBody["labels"].(map[string]any)
	if labels["jobvm"] != "cli-insights" || labels["jobvm-query"] != "daily-rollup" {
		t.Errorf("unexpected labels: %+v", labels)
	}
	if res.BytesProcessed != 2048 || res.BytesBilled != 10485760 || len(res.Rows) != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, ok := res.Rows[0]["real"]; ok {
		t.Errorf("NULL column should be omitted: %+v", res.Rows[0])
	}
	if res.Rows[1]["real"] != "0" {
		t.Errorf("zero column should stay '0': %+v", res.Rows[1])
	}
}

func TestBigQueryClientErrorsAndCancel(t *testing.T) {
	var cancelled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/projects/notfound/queries":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Not found: Dataset"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/projects/apierr/queries":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobComplete": true,
				"errors":      []map[string]string{{"reason": "invalidQuery", "message": "bad SQL"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/nested/queries":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobComplete": true,
				"schema":      map[string]any{"fields": []map[string]string{{"name": "arr"}}},
				"rows":        []map[string]any{{"f": []any{map[string]any{"v": []any{"x"}}}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/slow/queries":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobComplete":  false,
				"jobReference": map[string]string{"projectId": "slow", "jobId": "job-slow"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/slow/jobs/job-slow/cancel":
			cancelled = true
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := &BigQueryClient{API: &HTTPAPI{Client: srv.Client()}, BaseURL: srv.URL, PollInterval: time.Millisecond, MaxPolls: 1}
	if _, err := cl.Query(context.Background(), "notfound", insights.Query{SQL: "SELECT 1"}); !IsNotFound(err) {
		t.Errorf("notfound err = %v", err)
	}
	if _, err := cl.Query(context.Background(), "apierr", insights.Query{SQL: "SELECT 1"}); err == nil || !strings.Contains(err.Error(), "invalidQuery") {
		t.Errorf("apierr err = %v", err)
	}
	if _, err := cl.Query(context.Background(), "nested", insights.Query{SQL: "SELECT 1"}); err == nil || !strings.Contains(err.Error(), "unsupported value type") {
		t.Errorf("nested err = %v", err)
	}
	if _, err := cl.Query(context.Background(), "slow", insights.Query{SQL: "SELECT 1"}); err == nil || !cancelled {
		t.Errorf("slow err=%v cancelled=%v", err, cancelled)
	}
}
