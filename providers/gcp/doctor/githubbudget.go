// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.github-budget: did the GitHub budget guard of the controller act in
// the last 24 h (server/ghbudget.go, docs/design/swap-and-free-list.md,
// "The GitHub budget guard")? The controller writes the event
// github.budget (reason optional_skipped) each time that it skips an
// optional GitHub step, because the core rate limit of an owner is low.
// The check counts these events. It reads Cloud Logging only. An event
// holds an owner name, a step and the numbers of the bucket; no secret.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

const (
	// budgetWindow is the time that the check reads.
	budgetWindow = 24 * time.Hour
	// budgetMaxLines limits the log lines that the check reads.
	budgetMaxLines = 2000
)

func budgetFilter(install string, since time.Time) string {
	return EventFilter(install, since, string(events.GitHubBudget))
}

func (c *Checker) githubBudget(ctx context.Context) provider.Result {
	now := c.now()
	since := now.Add(-budgetWindow)
	install := c.F.Get("JOBVM_INSTALL", c.F.Name)
	es, err := ReadLogs(ctx, c.API, c.F.Project, budgetFilter(install, since), budgetMaxLines)
	if err != nil {
		return apiErr("read events from Cloud Logging", err)
	}
	steps := map[string]int{}
	owners := map[string]int{}
	var total int
	var newest events.Record
	for _, e := range es {
		r, ok := events.FromFields(e.Timestamp, e.JSONPayload)
		if !ok || r.Time.Before(since) || r.Event != string(events.GitHubBudget) {
			continue
		}
		total++
		step, _ := r.Details["step"].(string)
		owner, _ := r.Details["owner"].(string)
		steps[step]++
		owners[owner]++
		if r.Time.After(newest.Time) {
			newest = r
		}
	}
	if total == 0 {
		floor, err := optionalFloorText(c.F)
		if err != nil {
			return warn(docsurl.Links("set JOBVM_GITHUB_OPTIONAL_PCT and JOBVM_GITHUB_RESERVE_PCT to values that the controller accepts (docs/design/swap-and-free-list.md, \"The GitHub budget guard\")"),
				"the GitHub budget guard did not act in the last 24 h, but the controller refuses its settings at the start: %v", err)
		}
		return pass("the GitHub budget guard did not act in the last 24 h (%s)", floor)
	}
	more := ""
	if len(es) >= budgetMaxLines {
		more = " or more"
	}
	var details []string
	for _, s := range slices.Sorted(maps.Keys(steps)) {
		details = append(details, fmt.Sprintf("step %s: %d", s, steps[s]))
	}
	for _, o := range slices.Sorted(maps.Keys(owners)) {
		details = append(details, fmt.Sprintf("owner %s: %d", o, owners[o]))
	}
	details = append(details, fmt.Sprintf("newest: %s, owner %v, %v of %v calls left (floor %v), reset %v",
		newest.Time.UTC().Format(time.RFC3339), newest.Details["owner"], newest.Details["remaining"],
		newest.Details["limit"], newest.Details["floor"], newest.Details["reset"]))
	r := warn(docsurl.Links("the GitHub rate limit of an installation was low: add a GitHub App to the pool (docs/github-apps.md) "+
		"or spread the bursts; while the guard acts, waiting jobs get new VMs in place of free runners (docs/design/swap-and-free-list.md)"),
		"the GitHub budget guard skipped %d%s optional GitHub steps in the last 24 h (the core rate limit of an owner was below JOBVM_GITHUB_OPTIONAL_PCT)",
		total, more)
	r.Details = details
	return r
}

// optionalFloorText tells the floor of the budget guard as the controller
// reads it: it uses the parsers of the controller (github.ReserveConfig
// and github.OptionalConfig) on the raw values, not trimmed. When
// JOBVM_GITHUB_OPTIONAL_PCT is not set, the floor is the larger of 20 and
// JOBVM_GITHUB_RESERVE_PCT. A value that parses as 0 ("0", "00", "+0")
// turns the guard off. err is the error of the controller for a bad value.
func optionalFloorText(f *Facts) (string, error) {
	getenv := func(k string) string { return f.Env[k] }
	reserve, err := github.ReserveConfig(getenv)
	if err != nil {
		return "", err
	}
	n, err := github.OptionalConfig(getenv, reserve)
	if err != nil {
		return "", err
	}
	v := getenv("JOBVM_GITHUB_OPTIONAL_PCT")
	switch {
	case v == "":
		return fmt.Sprintf("JOBVM_GITHUB_OPTIONAL_PCT %d, the default: the larger of %d and JOBVM_GITHUB_RESERVE_PCT",
			n, github.DefaultOptionalPercent), nil
	case n == 0:
		return fmt.Sprintf("JOBVM_GITHUB_OPTIONAL_PCT %q: the guard is off", v), nil
	}
	return fmt.Sprintf("JOBVM_GITHUB_OPTIONAL_PCT %d", n), nil
}
