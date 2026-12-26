// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/jobvm/cli/internal/pages"
)

// TestListRunnersPages: 250 runners give 3 page calls, and all runners.
func TestListRunnersPages(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/acme/web/actions/runners" || r.URL.Query().Get("per_page") != "100" {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusBadRequest)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var rs []Runner
		for i := (page - 1) * 100; i < min(page*100, 250); i++ {
			rs = append(rs, Runner{ID: int64(i), Name: fmt.Sprintf("jobvm-%d", i), Busy: i%2 == 0})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 250, "runners": rs})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("x"), HTTP: srv.Client()}
	rs, err := c.ListRunners(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 250 || calls != 3 || rs[249].Name != "jobvm-249" || !rs[0].Busy {
		t.Fatalf("%d runners in %d calls", len(rs), calls)
	}
}

// A target with more runners than the limit gives the known part and an
// error, not a short list that looks complete. A target with exactly the
// limit is complete.
func TestListRunnersTooMany(t *testing.T) {
	for _, tc := range []struct {
		total int
		short bool
	}{{MaxRunnerPages * 100, false}, {MaxRunnerPages*100 + 1, true}} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			json.NewEncoder(w).Encode(map[string]any{"total_count": tc.total, "runners": make([]Runner, 100)})
		}))
		c := &Client{BaseURL: srv.URL, Tokens: StaticToken("x"), HTTP: srv.Client()}
		rs, err := c.ListRunners(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 1})
		srv.Close()
		if errors.Is(err, pages.ErrIncomplete) != tc.short || (err != nil) != tc.short {
			t.Errorf("%d runners: error %v, want incomplete %v", tc.total, err, tc.short)
		}
		if len(rs) != MaxRunnerPages*100 || calls != MaxRunnerPages {
			t.Errorf("%d runners: got %d in %d calls", tc.total, len(rs), calls)
		}
	}
}
