// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/span30"
)

// wantsRepo tells if --repo selects a repository: all of them with no
// --repo. The full name must match. GitHub names have no case.
func (c common) wantsRepo(repo string) bool {
	return len(c.repos) == 0 || optimizewire.RepoIn(c.repos, repo)
}

// readEvents reads the events of an install for a report, only of the
// repositories of --repo. Each report reads its events here, so no report
// can forget the filter. keep names the details of the events that the
// report needs; none: all details.
func readEvents(ctx context.Context, c common, since time.Time, event string, max int, keep ...string) (rs []events.Record, truncated bool, err error) {
	rs, err = eventSource(ctx, c, since, event, max, keep...)
	if c.partOK && len(rs) > 0 && errors.Is(err, core.ErrReadQuota) {
		err, truncated = nil, true // the newest events, without a hole
	}
	if err != nil {
		return nil, false, quotaHint(ctx, err)
	}
	truncated = truncated || len(rs) >= max
	// The Cloud Logging filter has the repositories already.
	return slices.DeleteFunc(rs, func(r events.Record) bool { return !c.wantsRepo(r.Repo) && (r.Repo != "" || !c.andNoRepo) }), truncated, nil
}

// readSpec is one read of a report that needs two events.
type readSpec struct {
	event events.Name
	keep  []string
}

type eventsOf struct {
	rs  []events.Record
	cut bool
	err error
}

// readTwo runs two reads at the same time, with one progress line.
func readTwo(ctx context.Context, c common, since time.Time, max int, a, b readSpec) (out [2]eventsOf, err error) {
	ctx, _ = progress.Reading(ctx, "reads job events")
	c.client = newClient(ctx, c)
	var wg sync.WaitGroup
	for i, r := range []readSpec{a, b} {
		wg.Go(func() { out[i].rs, out[i].cut, out[i].err = readEvents(ctx, c, since, string(r.event), max, r.keep...) })
	}
	wg.Wait()
	return out, cmp.Or(out[0].err, out[1].err)
}

// cutWindow is the window of a read of readEvents: a truncated read starts
// at its oldest event.
func cutWindow(w span30.Window, rs []events.Record, truncated bool) span30.Window {
	if !truncated {
		return w
	}
	return w.Limit(len(rs), 0, func(i int) time.Time { return rs[i].Time })
}

// splitNoRepo takes the events with no repository out of rs, and counts
// them for each name.
func splitNoRepo(rs []events.Record) (of []events.Record, noRepo map[string]int) {
	for _, r := range rs {
		if r.Repo != "" {
			of = append(of, r)
			continue
		}
		if noRepo == nil {
			noRepo = map[string]int{}
		}
		noRepo[r.Event]++
	}
	return of, noRepo
}

// noRepoText tells which events a report with --repo leaves out.
func noRepoText(m map[string]int) string {
	n, names := 0, make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		n += m[k]
		names = append(names, fmt.Sprintf("%s %d", k, m[k]))
	}
	return fmt.Sprintf("Not in this report: %d events with no repository (%s). To see them, remove --repo.", n, strings.Join(names, ", "))
}

// repoNames is the text of --repo for a report.
func (c common) repoNames() string { return strings.Join(c.repos, ", ") }

// ofRepos is ", repository NAME" for the first line of a report, or "".
func ofRepos(repos []string) string {
	switch len(repos) {
	case 0:
		return ""
	case 1:
		return ", repository " + repos[0]
	}
	return ", repositories " + strings.Join(repos, ", ")
}

// noDataOf is the text of a report with no data for --repo. kind is the
// event that the report reads: a job can run and have no such event.
func noDataOf(kind string, repos []string) string {
	return "No " + kind + " data of " + strings.Join(repos, ", ") + " in this time. Check the name (OWNER/REPO), or use a longer --since."
}
