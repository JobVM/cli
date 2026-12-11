// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// TestSummaryEnforce: the status text tells if the runner cap applies.
// With license_enforce = false the controller applies no cap, so the text
// must not say "at most 2 runners". The state does not change.
func TestSummaryEnforce(t *testing.T) {
	v := testVerifier()
	grace := Evaluate(Stored{InstallID: "i", FirstStart: t0}, v, t0.Add(time.Hour), "")
	none := Evaluate(Stored{InstallID: "i", FirstStart: t0}, v, t0.Add(GracePeriod+time.Hour), "")
	expired := Evaluate(Stored{InstallID: "i", Token: "jvl1.bad"}, v, t0, "")
	if !grace.Grace || none.State != StateNone || !none.Degraded || expired.State != StateExpired {
		t.Fatalf("setup: %+v %+v %+v", grace, none, expired)
	}
	const limit = "at most 2 runners at the same time"
	const off = "degraded mode not enforced (license_enforce = false): no runner cap"
	unset, f, tr := "", "false", "true"
	for _, c := range []struct {
		name    string
		enforce *string // nil: not known
		want    string
		notWant []string
	}{
		{"true", &tr, "degraded mode: " + limit, []string{"license_enforce", "not enforced"}},
		{"false", &f, off, []string{"at most", "warnings only", "then degraded"}},
		{"unset", &unset, off, []string{"at most"}},
		{"unknown", nil, "degraded mode only with license_enforce = true: " + limit, []string{"not enforced"}},
	} {
		for _, s := range []Status{grace, none, expired} {
			if c.enforce != nil {
				s.SetEnforce(*c.enforce)
			}
			sum := s.Summary()
			if !strings.Contains(sum, c.want) {
				t.Errorf("%s/%s: %q has no %q", c.name, s.State, sum, c.want)
			}
			for _, w := range c.notWant {
				if strings.Contains(sum, w) {
					t.Errorf("%s/%s: %q has %q", c.name, s.State, sum, w)
				}
			}
			if s.Grace && !strings.Contains(sum, "first-install grace") {
				t.Errorf("%s: %q has no grace", c.name, sum)
			}
			// The doctor result is WARN in each case, with the same text.
			if r := DoctorResult(s, true, "license_id"); r.Status != provider.Warn || r.Reason != sum {
				t.Errorf("%s/%s: doctor %+v", c.name, s.State, r)
			}
		}
	}
	// The grace text with the cap on keeps the end of the grace.
	on := grace
	on.SetEnforce("true")
	if sum := on.Summary(); !strings.Contains(sum, "first-install grace: warnings only until 2026-11-15T10:00:00Z") {
		t.Errorf("grace: %q", sum)
	}
	// The setting does not change the state.
	a, b := none, none
	a.SetEnforce("false")
	b.SetEnforce("true")
	if a.State != b.State || a.Degraded != b.Degraded || a.Why != b.Why {
		t.Fatalf("the setting changed the state: %+v %+v", a, b)
	}
}

func TestParseEnforce(t *testing.T) {
	if EnforceDefault {
		t.Fatal("EnforceDefault is true: flip the default of license_enforce in terraform/license.tf and licenseEnforced in cmd/jobvm at the same time, then remove this check")
	}
	for in, want := range map[string]bool{"": EnforceDefault, "bogus": EnforceDefault, "true": true, " TRUE ": true, "1": true, "false": false, "0": false} {
		if got := ParseEnforce(in); got != want {
			t.Errorf("ParseEnforce(%q) = %v", in, got)
		}
	}
}

// TestManagerEnforce: the manager copies Enforce to its status, so the
// logs and the console tell if the cap applies.
func TestManagerEnforce(t *testing.T) {
	for _, on := range []bool{false, true} {
		e := newTestEnv(t, nil)
		e.m.Client = nil
		e.m.Enforce = &on
		ctx := context.Background()
		e.m.Tick(ctx)
		if s := e.m.Status(); s.Enforce == nil || *s.Enforce != on || !s.Grace {
			t.Fatalf("%v: grace status: %+v", on, s)
		}
		e.now = t0.Add(GracePeriod)
		e.m.Tick(ctx)
		s := e.m.Status()
		if s.Enforce == nil || *s.Enforce != on || !s.Degraded {
			t.Fatalf("%v: status: %+v", on, s)
		}
		logs := e.logs.String()
		if on {
			if !strings.Contains(s.Summary(), "degraded mode: at most 2 runners") || !strings.Contains(logs, "at most 2 runners") {
				t.Errorf("on: %q\n%s", s.Summary(), logs)
			}
			continue
		}
		if strings.Contains(s.Summary(), "at most") || !strings.Contains(s.Summary(), "not enforced") {
			t.Errorf("off: summary %q", s.Summary())
		}
		if strings.Contains(logs, "at most") || strings.Contains(logs, "until the grace ends") || !strings.Contains(logs, "not enforced") {
			t.Errorf("off: logs\n%s", logs)
		}
	}
}
