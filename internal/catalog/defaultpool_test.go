// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"math"
	"strings"
	"testing"
	"time"
)

func defaultPoolCatalog(t *testing.T, js string) *Catalog {
	t.Helper()
	c, err := Parse([]byte(`{"default_pool": ` + js + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDefaultPoolCheck(t *testing.T) {
	for _, tc := range []struct {
		js, err string
	}{
		{`{"size": 1}`, ""},
		{`{"size": 2, "hours": "7-20", "days": "1-6", "timezone": "Europe/Kyiv", "spot": true}`, ""},
		{`{"size": 1, "labels": "cpu=4"}`, ""},
		{`{"size": 1, "hours": "0-24", "days": "*"}`, ""},
		{`{"size": 0}`, "size"},
		{`{"size": 3}`, "size"},
		{`{"size": 1, "hours": "18-8"}`, "hours"},
		{`{"size": 1, "hours": "8"}`, "hours"},
		{`{"size": 1, "days": "mon"}`, "days"},
		{`{"size": 1, "timezone": "Mars/Base"}`, "timezone"},
		{`{"size": 1, "max_usd_month": -1}`, "max_usd_month"},
		{`{"size": 1, "labels": "runner=4cpu-linux-x64"}`, "own pools"},
		{`{"size": 1, "labels": "os=windows"}`, "Linux"},
		{`{"size": 1, "labels": "ssh=true"}`, "warm pool"},
	} {
		_, err := Parse([]byte(`{"default_pool": ` + tc.js + `}`))
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: err %v, want %q", tc.js, err, tc.err)
		}
	}
}

// TestDefaultPoolSchedule: Size VMs in the working hours of the time
// zone, 0 at night and on the days off (the schedule of Pool.SizeAt).
func TestDefaultPoolSchedule(t *testing.T) {
	c := defaultPoolCatalog(t, `{"size": 2, "timezone": "Europe/Kyiv", "spot": true}`)
	pools := c.Pools()
	if len(pools) != 1 || pools[0].Name != DefaultPoolName {
		t.Fatalf("pools %+v", pools)
	}
	d := pools[0]
	if d.Pool.Mode != "hot" || !d.Pool.Spot || d.Spec.CPU != 2 || d.Spec.Arch != "x64" {
		t.Errorf("pool %+v spec %+v", d.Pool, d.Spec)
	}
	kyiv, _ := time.LoadLocation("Europe/Kyiv")
	for _, tc := range []struct {
		at   string // local time in Kyiv
		want int
	}{
		{"2026-11-30 07:59", 0}, // Monday before 08:00
		{"2026-11-30 08:00", 2},
		{"2026-11-30 17:59", 2},
		{"2026-11-30 18:00", 0},
		{"2026-12-01 03:00", 0}, // night
		{"2026-12-04 12:00", 2}, // Friday
		{"2026-12-05 12:00", 0}, // Saturday
		{"2026-12-06 23:00", 0}, // Sunday
	} {
		at, err := time.ParseInLocation("2006-01-02 15:04", tc.at, kyiv)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Pool.SizeAt(at.UTC()); got != tc.want {
			t.Errorf("%s Kyiv: size %d, want %d", tc.at, got, tc.want)
		}
	}
	// Until 24:00: the off entry is 00:00 of the next day.
	p := (&DefaultPool{Size: 1, Hours: "6-24", Days: "1-5"}).Pool()
	for at, want := range map[string]int{"2026-11-30 23:59": 1, "2026-12-01 00:00": 0, "2026-12-05 00:30": 0, "2026-12-01 06:00": 1} {
		tm, _ := time.Parse("2006-01-02 15:04", at)
		if got := p.SizeAt(tm); got != want {
			t.Errorf("6-24 at %s: size %d, want %d", at, got, want)
		}
	}
}

// TestDefaultPoolAllDay: hours 0-24 keeps the VMs on each working day.
// Before 2026-12-22 the off entry won at 00:00, so the pool had no VM
// from the second day.
func TestDefaultPoolAllDay(t *testing.T) {
	p := (&DefaultPool{Size: 1, Hours: "0-24", Days: "1-5"}).Pool()
	for at, want := range map[string]int{"2026-11-29 23:59": 0, "2026-11-30 00:00": 1, "2026-12-01 00:00": 1, "2026-12-03 12:00": 1, "2026-12-04 23:59": 1, "2026-12-05 00:00": 0} {
		tm, _ := time.Parse("2006-01-02 15:04", at)
		if got := p.SizeAt(tm); got != want {
			t.Errorf("0-24 at %s: size %d, want %d", at, got, want)
		}
	}
}

func TestDefaultPoolCost(t *testing.T) {
	d := &DefaultPool{Size: 1}
	if h := d.HoursPerWeek(); h != 50 {
		t.Errorf("hours per week %d, want 50 (10 h x 5 days)", h)
	}
	// c4d-standard-2 spot with a 75 GB disk in us-central1 on 2026-12-15
	// (docs/prices.csv): 0.038501287 + 0.008219175 USD/h.
	got := d.CostUSDMonth(0.038501287 + 0.008219175)
	if math.Abs(got-10.15) > 0.01 {
		t.Errorf("cost %.4f USD/month, want about 10.15", got)
	}
	if d2 := (&DefaultPool{Size: 2}); math.Abs(d2.CostUSDMonth(1)-2*got/(0.038501287+0.008219175)) > 1e-9 {
		t.Error("the cost of 2 VMs is 2 times the cost of 1")
	}
	if h := (&DefaultPool{Size: 1, Hours: "7-19", Days: "1-6"}).HoursPerWeek(); h != 72 {
		t.Errorf("7-19 Mon-Sat: %d hours, want 72", h)
	}
}

// TestDefaultPoolResolve: a plain label with the spec of the pool uses
// the pool; another label, an extra key, a preset or a fleet does not.
func TestDefaultPoolResolve(t *testing.T) {
	c := defaultPoolCatalog(t, `{"size": 1, "labels": "cpu=4"}`)
	for _, tc := range []struct {
		labels []string
		want   string
	}{
		{[]string{"jobvm/cpu=4"}, DefaultPoolName},
		{[]string{"jobvm/cpu=4/env=staging"}, DefaultPoolName}, // env= does not change the VM
		{[]string{"jobvm/cpu=4/arch=x64"}, DefaultPoolName},    // the same spec
		{[]string{"jobvm/cpu=4/disk=100"}, ""},
		{[]string{"jobvm/cpu=2"}, ""},
		{[]string{"jobvm"}, ""},
		{[]string{"jobvm/runner=4cpu-linux-x64"}, ""},
	} {
		r, err := c.Resolve(tc.labels, "o/r")
		if err != nil {
			t.Fatalf("%v: %v", tc.labels, err)
		}
		if r.Pool != tc.want {
			t.Errorf("%v: pool %q, want %q", tc.labels, r.Pool, tc.want)
		}
	}
	// Without a default pool, a plain label has no pool.
	plain, _ := Parse(nil)
	if r, _ := plain.Resolve([]string{"jobvm"}, "o/r"); r.Pool != "" || len(plain.Pools()) != 0 {
		t.Errorf("no default pool: %q %v", r.Pool, plain.Pools())
	}
}

// TestDefaultPoolAutoLabel: without labels, the pool serves the label
// defaults first, then the label from SetDefaultPoolLabels.
func TestDefaultPoolAutoLabel(t *testing.T) {
	c := defaultPoolCatalog(t, `{"size": 1}`)
	if r, _ := c.Resolve([]string{"jobvm"}, "o/r"); r.Pool != DefaultPoolName {
		t.Errorf("label defaults: pool %q", r.Pool)
	}
	if r, _ := c.Resolve([]string{"jobvm/cpu=2"}, "o/r"); r.Pool != DefaultPoolName {
		t.Errorf("jobvm/cpu=2 is the label defaults: pool %q", r.Pool)
	}
	changed, err := c.SetDefaultPoolLabels("cpu=8/family=c4d")
	if err != nil || !changed {
		t.Fatalf("set: %v %v", changed, err)
	}
	if l, _ := c.DefaultPoolLabels(); l != "cpu=8/family=c4d" {
		t.Errorf("labels %q", l)
	}
	if r, _ := c.Resolve([]string{"jobvm/family=c4d/cpu=8"}, "o/r"); r.Pool != DefaultPoolName {
		t.Errorf("new label: pool %q", r.Pool)
	}
	if r, _ := c.Resolve([]string{"jobvm"}, "o/r"); r.Pool != "" {
		t.Errorf("old label: pool %q", r.Pool)
	}
	if d := c.Pools()[0]; d.Spec.CPU != 8 || d.Spec.Family != "c4d" {
		t.Errorf("pool spec %+v", d.Spec)
	}
	if changed, _ := c.SetDefaultPoolLabels("cpu=8/family=c4d"); changed {
		t.Error("the same label is no change")
	}
	if _, err := c.SetDefaultPoolLabels("os=windows"); err == nil {
		t.Error("a Windows label must not fit")
	}
	// A pool with its own label keeps it.
	fixed := defaultPoolCatalog(t, `{"size": 1, "labels": "cpu=4"}`)
	if changed, _ := fixed.SetDefaultPoolLabels("cpu=8"); changed {
		t.Error("a fixed label changed")
	}
}

func TestLabelKey(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   string
		ok     bool
	}{
		{[]string{"jobvm"}, "", true},
		{[]string{"self-hosted", "jobvm/cpu=4"}, "cpu=4", true},
		{[]string{"jobvm/ram=16/cpu=4/env=staging"}, "cpu=4/ram=16", true},
		{[]string{"jobvm/mem=16/cpu=4"}, "cpu=4/ram=16", true},
		{[]string{"jobvm/runner=4cpu-linux-x64"}, "", false},
		{[]string{"jobvm/fleet=x"}, "", false},
		{[]string{"jobvm/os=windows"}, "", false},
		{[]string{"jobvm/sticky=deps"}, "", false},
		{[]string{"ubuntu-latest"}, "", false},
	} {
		got, ok := LabelKey(tc.labels)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%v: %q %v, want %q %v", tc.labels, got, ok, tc.want, tc.ok)
		}
	}
}
