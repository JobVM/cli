// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"testing"
	"time"
)

func TestBrief(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	on, off := true, false
	lease := func(days int) *Lease { return &Lease{ExpiresAt: now.AddDate(0, 0, days)} }
	for name, tc := range map[string]struct {
		s             Status
		refresh       bool
		short, effect string
		steps         int
	}{
		"none":            {Status{State: StateNone, Enforce: &off}, true, "No license", "All jobs run. Without a valid license, JobVM shows this warning.", 4},
		"none, no server": {Status{State: StateNone, Enforce: &off}, false, "No license", "All jobs run. Without a valid license, JobVM shows this warning.", 2},
		"grace":           {Status{State: StateNone, Grace: true, GraceEnds: now.AddDate(0, 0, 3), Enforce: &on}, true, "No license", "All jobs run until 2026-12-27. Then at most 2 jobs run at the same time.", 4},
		"valid":           {Status{State: StateValid, Lease: lease(20)}, true, "Valid, 20 days left", "All jobs run.", 0},
		"valid, one day":  {Status{State: StateValid, Lease: lease(1)}, true, "Valid, 1 day left", "All jobs run.", 0},
		"valid, file":     {Status{State: StateValid, Lease: lease(20)}, false, "Valid, 20 days left", "All jobs run.", 2},
		"stale":           {Status{State: StateValid, Stale: true, Lease: lease(20)}, true, "Valid, 20 days left", "All jobs run.", 2},
		"ended":           {Status{State: StateExpired, Degraded: true, Lease: lease(-3), Enforce: &on}, true, "Ended on 2026-12-21", "At most 2 jobs run at the same time. The other jobs wait.", 3},
		"bad signature":   {Status{State: StateExpired, Degraded: true, Enforce: &off}, true, "Not valid", "All jobs run. Without a valid license, JobVM shows this warning.", 3},
		"damaged":         {Status{State: StateExpired, BadState: true, Enforce: &off}, true, "Not valid: the stored state is damaged", "All jobs run. Without a valid license, JobVM shows this warning.", 2},
		"not known":       {Status{}, true, "Not known", "JobVM is still loading the license.", 1},
	} {
		tc.s.Now = now
		b := tc.s.Brief(tc.refresh, false)
		if b.Short != tc.short || b.Effect != tc.effect || len(b.Steps) != tc.steps {
			t.Errorf("%s: %+v", name, b)
		}
	}
	if c := (Status{State: StateNone, Now: now}).Brief(true, true).Steps[1].Command; c != "JOBVM_LICENSE_ID=YOUR_LICENSE_ID" {
		t.Error(c)
	}
}
