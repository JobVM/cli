// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.state-lifecycle: the lifecycle rules of the state objects in the
// artifacts bucket (JOBVM_STATE_BUCKET; terraform/main.tf, "Artifacts
// bucket"). The job end claims and the pending records (state/items/),
// the re-run records (state/rerun/), the max-parallel slot records
// (state/maxpar/) and the usage claims (state/claims/) are one small
// object each. GCS deletes them with the Delete rules of the module:
// 3 days (state/items/), 45 days (state/rerun/ and state/maxpar/, one
// rule) and 40 days (state/claims/) after their last write. One bucket
// read (the lifecycle part only).
//
// A re-run record that is not done waits for the end of all jobs of its
// run attempt. A workflow run can last 35 days with no write to the
// record. An older module deletes state/rerun/ after 3 days with the
// rule of state/items/: the re-run can then lose the earlier jobs of the
// attempt. This check gives WARN for that rule.
//
// PASS: each rule exists with the module age or more. WARN: a rule is
// missing (the objects stay and grow; terraform apply adds the rule), or
// its age is shorter than the module age (GCS can delete a claim or a
// record that the controller still needs). FAIL: the bucket does not
// exist.

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/jobvm/cli/provider"
)

// stateRules are the Delete rules of the module: the prefix and the age
// in days.
var stateRules = []struct {
	Prefix string
	Age    int
	Why    string
}{
	{"state/items/", 3, "the job end claims and the pending records"},
	{"state/rerun/", 45, "the re-run records"},
	{"state/maxpar/", 45, "the max-parallel slot records"},
	{"state/claims/", 40, "the usage claims"},
}

func (c *Checker) stateLifecycle(ctx context.Context) provider.Result {
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("no JOBVM_STATE_BUCKET: the controller keeps no state objects in GCS (an older module)")
	}
	var b struct {
		Lifecycle struct {
			Rule []struct {
				Action struct {
					Type string `json:"type"`
				} `json:"action"`
				Condition struct {
					Age           *int     `json:"age"`
					MatchesPrefix []string `json:"matchesPrefix"`
				} `json:"condition"`
			} `json:"rule"`
		} `json:"lifecycle"`
	}
	if err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(bucket)+"?fields=lifecycle", &b); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "state bucket %s not found", bucket)
		}
		return c.apiErr("get bucket "+bucket, err)
	}
	var details, missing, short []string
	for _, want := range stateRules {
		age := -1
		for _, rule := range b.Lifecycle.Rule {
			if rule.Action.Type != "Delete" || rule.Condition.Age == nil || !slices.Contains(rule.Condition.MatchesPrefix, want.Prefix) {
				continue
			}
			if age < 0 || *rule.Condition.Age < age {
				age = *rule.Condition.Age
			}
		}
		switch {
		case age < 0:
			missing = append(missing, want.Prefix)
			details = append(details, fmt.Sprintf("%s (%s): no Delete rule; the objects stay", want.Prefix, want.Why))
		case age < want.Age:
			short = append(short, want.Prefix)
			details = append(details, fmt.Sprintf("%s (%s): Delete after %d days, shorter than the %d days of the module", want.Prefix, want.Why, age, want.Age))
		default:
			details = append(details, fmt.Sprintf("%s (%s): Delete after %d days", want.Prefix, want.Why, age))
		}
	}
	var r provider.Result
	switch {
	case len(missing) > 0:
		r = warn("terraform apply: the module of this release adds the lifecycle rules of the artifacts bucket",
			"bucket %s has no Delete rule for %s: one object for each job or run attempt stays in the bucket", bucket, strings.Join(missing, ", "))
	case len(short) > 0:
		r = warn("remove the shorter rule, or terraform apply the module rules",
			"bucket %s deletes %s before the module age: the controller can lose a claim or a record that it still needs", bucket, strings.Join(short, ", "))
	default:
		r = pass("bucket %s deletes the state items after 3 days, the usage claims after 40 days, and the re-run records and the max-parallel slot records after 45 days", bucket)
	}
	r.Details = details
	return r
}
