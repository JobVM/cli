// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"testing"
	"time"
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
