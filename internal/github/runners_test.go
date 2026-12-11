// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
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
