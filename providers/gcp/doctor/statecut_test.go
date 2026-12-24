// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/provider"
)

// cutStore is a GCSState on a fake bucket with objs. The connection ends
// 5 bytes before the end of each answer for the object cut (a read), and
// before the end of each answer to a write. status is the HTTP status of
// these answers.
func cutStore(t *testing.T, objs map[string]string, cut string, status int) (st *GCSState, writes *int) {
	t.Helper()
	writes = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(code, missing int, body string) {
			w.Header().Set("X-Goog-Generation", "7")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(code)
			io.WriteString(w, body[:len(body)-missing])
		}
		if r.Method == http.MethodPost {
			*writes++
			answer(status, 5, `{"generation":"8"}`)
			return
		}
		if r.URL.Path == "/storage/v1/b/bkt/o" {
			items := []map[string]string{}
			for k := range objs {
				items = append(items, map[string]string{"name": "state/" + k + ".json"})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
			return
		}
		key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/bkt/o/state/"), ".json")
		body, ok := objs[key]
		switch {
		case key == cut:
			answer(status, 5, body)
		case !ok:
			http.Error(w, "no such object", http.StatusNotFound)
		default:
			answer(http.StatusOK, 0, body)
		}
	}))
	t.Cleanup(srv.Close)
	return &GCSState{API: &HTTPAPI{Client: srv.Client()}, Bucket: "bkt", Prefix: "state/", Base: srv.URL}, writes
}

// jobvm usage: a count whose answer is cut is an error. Before, the report
// had 190 of the 200 jobs and no error.
func TestCutStateReadUsage(t *testing.T) {
	st, _ := cutStore(t, map[string]string{
		"usage/production/2026-12/00": `{"jobs":190}`, "usage/production/2026-12/01": `{"jobs":10}`,
	}, "usage/production/2026-12/01", http.StatusOK)
	r, err := usage.BuildReport(context.Background(), st, "production", 0, 1, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "read gs://bkt/state/usage/production/2026-12/01.json") {
		t.Errorf("%d jobs, error %v", r.Jobs, err)
	}
}

// jobvm spend: the budget stop is active, but its answer is cut. Before,
// the status showed no stop, and "resume" said that no stop is active.
func TestCutStateReadSpend(t *testing.T) {
	st, writes := cutStore(t, map[string]string{"spend/production/stop": `{"stopped":true,"until":"2027-01-01T00:00:00Z"}`},
		"spend/production/stop", http.StatusOK)
	l := &spend.Ledger{Store: st, Env: "production", TTL: -1}
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	if s, err := l.GetStop(context.Background(), now); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("status: stop %+v, error %v", s, err)
	}
	if _, err := l.Resume(context.Background(), "me", now); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("resume: error %v", err)
	}
	// An update must not write a new value over a value that it did not
	// read (jobvm control set-mode).
	err := provider.UpdateState(context.Background(), st, "spend/production/stop", func([]byte) ([]byte, error) { return []byte(`{}`), nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) || *writes != 0 {
		t.Errorf("update: error %v, %d writes", err, *writes)
	}
}

// The status of a cut answer keeps its meaning: only the text is cut.
func TestCutStateStatus(t *testing.T) {
	ctx := context.Background()
	const long = `{"error":"a long text"}`
	st, _ := cutStore(t, map[string]string{"k": long}, "k", http.StatusNotFound)
	if b, _, err := st.Get(ctx, "k"); b != nil || err != nil {
		t.Errorf("404: %q %v", b, err)
	}
	st, _ = cutStore(t, map[string]string{"k": long}, "k", http.StatusForbidden)
	if _, _, err := st.Get(ctx, "k"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("403: %v", err)
	}
	if err := st.Put(ctx, "k", []byte(`{}`), "7"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("write, 403: %v", err)
	}
	st, _ = cutStore(t, nil, "", http.StatusPreconditionFailed)
	if err := st.Put(ctx, "k", []byte(`{}`), "7"); !errors.Is(err, provider.ErrStateConflict) {
		t.Errorf("write, 412: %v", err)
	}
	// Status 200: the bucket has the new value.
	st, _ = cutStore(t, nil, "", http.StatusOK)
	if err := st.Put(ctx, "k", []byte(`{}`), "7"); err != nil {
		t.Errorf("write, 200: %v", err)
	}
}

// A value over the limit of 1 MiB is an error, not a value without its end.
func TestLargeStateRead(t *testing.T) {
	st, _ := cutStore(t, map[string]string{"k": strings.Repeat(" ", 1<<20) + `{}`, "max": strings.Repeat(" ", 1<<20)}, "", 0)
	if b, _, err := st.Get(context.Background(), "k"); err == nil || !strings.Contains(err.Error(), "more than 1048576 bytes") {
		t.Errorf("%d bytes, error %v", len(b), err)
	}
	if b, _, err := st.Get(context.Background(), "max"); err != nil || len(b) != 1<<20 {
		t.Errorf("%d bytes, error %v", len(b), err)
	}
}
