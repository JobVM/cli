// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.scale-sets: the health of the scale set listener (pull intake) in
// the last 24 h, from the decision events in Cloud Logging (read only):
//
//   - scaleset.labels_mismatch (G6): GitHub answered 200 to a label
//     update of a scale set and kept the old labels. WARN.
//   - scaleset.reconnect (G1): a message poll had no answer before its
//     deadline, and the listener opened a new session. WARN at
//     reconnectWarnMin or more in 24 h.
//
// See docs/scale-sets.md.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/catalog"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

const (
	// scaleSetWindow is the time that the check reads.
	scaleSetWindow = 24 * time.Hour
	// scaleSetMaxLines limits the log lines that the check reads.
	scaleSetMaxLines = 1000
	// reconnectWarnMin: this many forced reconnects in the window give WARN.
	reconnectWarnMin = 3
)

func scaleSetFilter(o Origin, install string, since time.Time) string {
	return EventFilter(o, install, since, "") + fmt.Sprintf(` AND jsonPayload.event=(%q OR %q)`,
		events.ScaleSetLabelsMismatch, events.ScaleSetReconnect)
}

// hasScaleSets tells if the catalog of the install has a fleet with
// scale_set = true.
func (c *Checker) hasScaleSets() bool {
	js := c.F.Get("JOBVM_CATALOG", "")
	if js == "" {
		return false
	}
	cat, err := catalog.Parse([]byte(js))
	return err == nil && len(cat.ScaleSetFleets()) > 0
}

func (c *Checker) scaleSets(ctx context.Context) provider.Result {
	now := c.now()
	since := now.Add(-scaleSetWindow)
	install := c.F.Get("JOBVM_INSTALL", c.F.Name)
	es, err := ReadLogs(ctx, c.API, c.F.Project, scaleSetFilter(c.origin(ctx), install, since), scaleSetMaxLines)
	if err != nil {
		return c.apiErr("read events from Cloud Logging", err)
	}
	reconnects := map[string]int{}
	var mismatch []string
	var total int
	for _, e := range es {
		r, ok := events.FromFields(e.Timestamp, e.JSONPayload)
		if !ok || r.Time.Before(since) {
			continue
		}
		fleet, _ := r.Details["fleet"].(string)
		switch r.Event {
		case string(events.ScaleSetReconnect):
			reconnects[fleet]++
			total++
		case string(events.ScaleSetLabelsMismatch):
			d := fmt.Sprintf("%s fleet %s: want labels %s, GitHub has %s", r.Time.UTC().Format(time.RFC3339), fleet,
				detailList(r.Details["want"]), detailList(r.Details["got"]))
			mismatch = append(mismatch, d)
		}
	}
	var details []string
	if len(mismatch) > 0 {
		details = append(details, mismatch[:min(len(mismatch), 5)]...)
	}
	fleets := make([]string, 0, len(reconnects))
	for f := range reconnects {
		fleets = append(fleets, f)
	}
	slices.Sort(fleets)
	for _, f := range fleets {
		details = append(details, fmt.Sprintf("fleet %s: %d forced reconnects (stuck message polls)", f, reconnects[f]))
	}
	var res provider.Result
	switch {
	case len(mismatch) > 0:
		res = warn("restart the listener service: it tries the update again; when the labels stay wrong, "+
			docsurl.Links("delete the scale set in the GitHub settings (Actions, Runners) and restart the listener service to create it again (docs/scale-sets.md#labels)"),
			"%d scale set label updates had no effect in 24 h: GitHub answered 200 and kept the old labels", len(mismatch))
	case total >= reconnectWarnMin:
		res = warn("read the listener logs (\"scaleset: message poll stuck\"); check the egress of the listener service "+
			docsurl.Links("(proxy, NAT, firewall) and https://www.githubstatus.com (docs/scale-sets.md#dead-connections)"),
			"%d forced reconnects of the scale set listener in 24 h: message polls had no answer before the deadline", total)
	default:
		res = pass("no label mismatch; %d forced reconnects of the scale set listener in 24 h", total)
	}
	res.Details = details
	return res
}

// detailList formats a list of names from the JSON details of an event.
func detailList(v any) string {
	l, ok := v.([]any)
	if !ok || len(l) == 0 {
		return "(none)"
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		out = append(out, fmt.Sprint(x))
	}
	return "[" + strings.Join(out, ", ") + "]"
}
