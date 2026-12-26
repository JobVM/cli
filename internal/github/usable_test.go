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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/pages"
)

// The rate-limit reserve counts the budget of a credential only when the
// credential can still make calls for the owner. A dead App that still
// counts hides a low budget, and then no budget stays for the launches.
func TestTokenUsableApp(t *testing.T) {
	f := newFake(t)
	p, c, now := twoApps(t, f)
	check := func(when, cred, owner string, inst int64, want bool) {
		t.Helper()
		if got := p.TokenUsable(cred, owner, inst); got != want {
			t.Errorf("%s: TokenUsable(%s, %s, %d) = %v, want %v", when, cred, owner, inst, got, want)
		}
	}
	check("no installation list", "jobvm-1", "acme", 11, true)
	if err := p.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	check("installed", "jobvm-1", "acme", 11, true)
	check("owner in another case", "jobvm-2", "acme", 21, true)
	check("installation of another App", "jobvm-1", "acme", 21, false)
	check("not installed on the owner", "jobvm-1", "other", 11, false)
	check("not in the pool", "jobvm-9", "acme", 11, false)

	// The owner removes App 2: GitHub answers 404 to its token request.
	f.mu.Lock()
	f.tokenErr[2] = 404
	f.mu.Unlock()
	f.set(11, ok(10, now.Add(time.Hour))) // App 1 has less budget: the pool tries App 2 first
	for range 3 {
		_, _ = c.FindRunner(context.Background(), acme, "x")
	}
	check("App removed", "jobvm-2", "acme", 21, false)
	check("App removed, no owner", "jobvm-2", "", 21, false)
	check("the other App", "jobvm-1", "acme", 11, true)
}

// An App with more installations than the limit of the list. The pool
// keeps the owners that it knows. An owner that is not in the list is
// unknown, not removed: its token stays usable.
func TestInstallationsTooMany(t *testing.T) {
	var full atomic.Bool
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		type m = map[string]any
		if !full.Load() { // 1,100 owners: 11 pages of 100 and one empty page
			var l []m
			for i := (page - 1) * 100; i < min(page*100, 1100); i++ {
				l = append(l, m{"id": i + 1, "account": m{"login": fmt.Sprintf("Org-%d", i+1)}})
			}
			json.NewEncoder(w).Encode(l)
			return
		}
		l := make([]m, 100)
		for i := range l { // the list has no end; org-1 is suspended
			l[i] = m{"id": 1, "account": m{"login": "org-1"}, "suspended_at": "2026-12-01T00:00:00Z"}
		}
		json.NewEncoder(w).Encode(l)
	}))
	defer srv.Close()
	f := newFake(t)
	p, _, _ := twoApps(t, f)
	var app *App
	for _, cs := range p.creds {
		if cs.Name == "jobvm-1" {
			cs.App.BaseURL, app = srv.URL, cs.App
		}
	}
	if err := p.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !p.TokenUsable("jobvm-1", "org-1100", 1100) || p.TokenUsable("jobvm-1", "org-1100", 5) {
		t.Error("the owner after the 1,000th installation is not known")
	}
	full.Store(true)
	calls = 0
	l, err := app.Installations(context.Background())
	if !errors.Is(err, pages.ErrIncomplete) || len(l) != maxInstallPages*100 || calls != maxInstallPages {
		t.Fatalf("%d installations in %d calls, error %v; want the known part and ErrIncomplete", len(l), calls, err)
	}
	if err := p.Refresh(context.Background()); err != nil {
		t.Fatalf("a list that is not complete is not an error of the refresh: %v", err)
	}
	if !p.TokenUsable("jobvm-1", "org-1100", 1100) || !p.TokenUsable("jobvm-1", "org-20000", 20000) {
		t.Error("an owner that is not in the known part counts as removed")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cs := range p.creds {
		if cs.Name == "jobvm-1" {
			if _, ok := cs.installs["org-1"]; ok || cs.installs["org-2"] != 2 {
				t.Errorf("installs: %d, org-1 known %v; want no suspended owner and the owners of before", len(cs.installs), ok)
			}
		}
	}
}
