// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.capacity-advice (docs/capacity-advice.md). It reads
// the capacity advice cache of the controller from the state bucket (the
// key capadvice.StateKey) and shows its age and the scores. It never
// fails: the launcher works without the advice (fail-open).

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/capadvice"
	"github.com/jobvm/cli/provider"
)

// adviceFix is the fix for a denied advice call.
const adviceFix = "grant roles/compute.viewer (it has compute.advice.capacity) to the controller service account: terraform apply with capacity_advice = true"

func (c *Checker) capacityAdvice(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	if v := c.F.Get("JOBVM_CAPACITY_ADVICE", ""); v == "" {
		return skip("the controller has no JOBVM_CAPACITY_ADVICE: apply the Terraform module of this version to turn the advice on")
	} else if on, _ := strconv.ParseBool(v); !on {
		return skip("capacity advice is off (capacity_advice = false)")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: each controller instance keeps its own advice cache, and the doctor cannot read it")
	}
	raw, _, err := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}.Get(ctx, capadvice.StateKey)
	if err != nil {
		res := c.stateErr("capacity advice state", err)
		if res.Status == provider.Fail {
			res.Status = provider.Warn // the advice is fail-open
		}
		return res
	}
	if len(raw) == 0 {
		return warn("wait for the first refresh (at the controller start and at each janitor tick), then run jobvm doctor again",
			"no capacity advice cache yet; the launcher uses the plan order without advice")
	}
	var s capadvice.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return warn("delete the object state/"+capadvice.StateKey+" in the state bucket; the next janitor tick writes it again (gcp.janitor)", "bad capacity advice state: %v", err)
	}
	now := c.now()
	age := now.Sub(s.Updated).Round(time.Second)
	interval, _ := time.ParseDuration(s.Interval)
	if interval <= 0 {
		interval = capadvice.DefaultInterval
	}
	details := adviceLines(s, now)
	var res provider.Result
	switch {
	case s.Status == "denied":
		res = warn(adviceFix, "the advice API denied the call (missing permission compute.advice.capacity); refreshed %s ago; the launcher uses no advice", age)
		if s.Error != "" {
			details = append([]string{readErrs.Line("error: " + s.Error)}, details...)
		}
	case age > 3*interval:
		res = warn("run gcloud run services logs read NAME-controller --project PROJECT --region REGION and look for \"capacity advice\"; check the janitor schedule (gcp.janitor)",
			"the capacity advice cache is %s old (interval %s); the launcher ignores entries older than %s", age, interval, 3*interval)
	case s.Status == "error" || s.Status == "partial":
		res = warn("run gcloud run services logs read NAME-controller --project PROJECT --region REGION and look for \"capacity advice\"", "the last refresh %s ago had errors (%s): %s", age, s.Status, s.Error)
	default:
		res = pass("capacity advice cache refreshed %s ago (interval %s), %d calls, %d zone entries", age, interval, s.Calls, len(s.Entries))
	}
	res.Details = details
	return res
}

// adviceLines has one line for each region and machine type: the score,
// the estimated uptime and the zones.
func adviceLines(s capadvice.Snapshot, now time.Time) []string {
	type group struct {
		region, mt string
		score      float64
		uptime     int64
		read       time.Time
		zones      []string
	}
	var gs []*group
	find := func(e capadvice.Entry) *group {
		for _, g := range gs {
			if g.region == e.Region && g.mt == e.MachineType {
				return g
			}
		}
		g := &group{region: e.Region, mt: e.MachineType}
		gs = append(gs, g)
		return g
	}
	for _, e := range s.Entries {
		g := find(e)
		if e.Read.After(g.read) {
			g.read = e.Read
		}
		switch e.State {
		case capadvice.Scored:
			g.score, g.uptime = e.Score, e.UptimeSec
			g.zones = append(g.zones, fmt.Sprintf("%s(%d)", e.Zone, e.VMs))
		case capadvice.NotOffered:
			g.zones = append(g.zones, e.Zone+"(not offered)")
		default:
			g.zones = append(g.zones, e.Zone+"(0)")
		}
	}
	var out []string
	for _, g := range gs {
		slices.Sort(g.zones)
		up := "uptime unknown"
		if g.uptime > 0 {
			up = "uptime " + (time.Duration(g.uptime) * time.Second).String()
		}
		out = append(out, fmt.Sprintf("%s %s: score %.2f, %s, read %s ago; zones %s", g.region, g.mt, g.score, up,
			now.Sub(g.read).Round(time.Second), strings.Join(g.zones, " ")))
	}
	return out
}
