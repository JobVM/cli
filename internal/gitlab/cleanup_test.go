// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

const deleteRunnerRoute = "DELETE /runners/:id"

// The stored token goes away only when GitLab has no runner for it. A
// runner with no stored token needs a token reset, and that reset breaks
// the VMs that use the old token.
func TestCleanupKeepsTheTokenOnError(t *testing.T) {
	const tag = "jobvm/cpu=2"
	target := provider.ForgeTarget{Owner: "acme", Repo: "web"}
	for _, c := range []struct {
		name    string
		edit    func(e *pruneEnv)
		failed  bool
		lost    bool
		runner  bool // the runner stays
		secrets int
	}{
		{name: "normal", edit: func(*pruneEnv) {}},
		{name: "GitLab refuses the runner delete", edit: func(e *pruneEnv) { e.fake.FailRoute[deleteRunnerRoute] = 403 }, failed: true, runner: true, secrets: 1},
		{name: "the runner list fails", edit: func(e *pruneEnv) { e.fake.FailRoute["GET /projects/:id/runners"] = 403 }, failed: true, runner: true, secrets: 1},
		{name: "the project is gone", edit: func(e *pruneEnv) { delete(e.fake.Projects, "acme/web") }, runner: true},
		{name: "lock lost before the runner delete", edit: func(e *pruneEnv) { e.forge.Lock = &testLocker{failAt: 1} }, failed: true, lost: true, runner: true, secrets: 1},
		{name: "lock lost before the token delete", edit: func(e *pruneEnv) { e.forge.Lock = &testLocker{failAt: 2} }, failed: true, lost: true, secrets: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newPruneEnv(t)
			name := e.runner(t, tag, gitlab.ProjectRunner, "acme/web")
			if len(e.sec.Names()) != 1 {
				t.Fatalf("secrets %v", e.sec.Names())
			}
			c.edit(e)
			err := e.forge.Cleanup(context.Background(), target, name)
			if (err != nil) != c.failed || errors.Is(err, gitlab.ErrLockLost) != c.lost {
				t.Errorf("error %v", err)
			}
			if e.fake.HasRunner(name) != c.runner || len(e.sec.Names()) != c.secrets {
				t.Errorf("runner %v, secrets %v; want runner %v and %d secrets", e.fake.HasRunner(name), e.sec.Names(), c.runner, c.secrets)
			}
		})
	}
}

// The runner janitor deletes a token only when it read that the runner is
// gone. An error of the read tells nothing.
func TestDeleteStaleTokenKeepsTheTokenOnError(t *testing.T) {
	const tag = "jobvm/cpu=2"
	target := provider.ForgeTarget{Owner: "acme", Repo: "web"}
	noRunner := func(e *pruneEnv) { clear(e.fake.Runners) }
	for _, c := range []struct {
		name    string
		edit    func(e *pruneEnv)
		did     string
		failed  bool
		secrets int
	}{
		{"runner gone", noRunner, gitlab.TokenDeleted, false, 0},
		{"project gone", func(e *pruneEnv) { delete(e.fake.Projects, "acme/web") }, gitlab.TokenDeleted, false, 0},
		{"runner back", func(*pruneEnv) {}, gitlab.TokenRunnerBack, false, 1},
		{"list refused", func(e *pruneEnv) { noRunner(e); e.fake.FailRoute["GET /projects/:id/runners"] = 403 }, "", true, 1},
		{"lock lost", func(e *pruneEnv) { noRunner(e); e.forge.Lock = &testLocker{failAt: 1} }, "", true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newPruneEnv(t)
			name := e.runner(t, tag, gitlab.ProjectRunner, "acme/web")
			c.edit(e)
			did, err := e.forge.DeleteStaleToken(context.Background(), target, name)
			if did != c.did || (err != nil) != c.failed || len(e.sec.Names()) != c.secrets {
				t.Errorf("%q, %v, secrets %v; want %q, error %v, %d secrets", did, err, e.sec.Names(), c.did, c.failed, c.secrets)
			}
		})
	}
}
