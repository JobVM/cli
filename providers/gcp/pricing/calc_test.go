// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// nodeOrSkip returns the node binary. The calculator tests need Node.js;
// CI sets JOBVM_REQUIRE_NODE=1 so that they cannot skip there.
func nodeOrSkip(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("JOBVM_REQUIRE_NODE") != "" {
			t.Fatal("node not found and JOBVM_REQUIRE_NODE is set")
		}
		t.Skip("node not found")
	}
	return p
}

// TestCalculatorJSUnit runs the JS unit tests of calc.js.
func TestCalculatorJSUnit(t *testing.T) {
	node := nodeOrSkip(t)
	out, err := exec.Command(node, "calc/calc_test.js").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("calc_test.js: %v\n%s", err, out)
	}
}

// TestCalculatorJS compares the calculator (JS) with the Go code on the
// fixture prices: the shape rules, the custom price and the job cost.
func TestCalculatorJS(t *testing.T) {
	node := nodeOrSkip(t)
	b := fixtureBook(t)
	dir := t.TempDir()
	data, _ := json.Marshal(NewCalcData(b))
	type tc struct {
		Region string  `json:"region"`
		Family string  `json:"family"`
		CPU    int     `json:"cpu"`
		GB     float64 `json:"gb"`
		Sec    float64 `json:"sec"`
	}
	cases := []tc{
		{"us-central1", "n2", 4, 8, 5},
		{"us-central1", "n2", 4, 48, 300},
		{"us-central1", "n2d", 2, 4, 30},
		{"us-central1", "n2d", 6, 24, 5}, // n2d has no 6 vCPU custom shape
		{"us-central1", "e2", 4, 48, 5},  // e2 has no extended memory
		{"us-central1", "n4", 4, 4, 5},   // n4 needs 2 GB per vCPU
		{"us-central1", "n4", 4, 8, 5},
		{"europe-west1", "e2", 2, 3, 59},
		{"us-central1", "c4a", 4, 16, 45},  // predefined
		{"us-central1", "c3d", 4, 16, 600}, // predefined, no custom
		{"us-central1", "n2d", 4, 16, 10},  // predefined: no custom price
		{"us-central1", "n1", 2, 7.5, 10},  // predefined n1
	}
	cj, _ := json.Marshal(cases)
	dp, cp := filepath.Join(dir, "data.json"), filepath.Join(dir, "cases.json")
	if err := os.WriteFile(dp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cp, cj, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "calc/calc_test.js", dp, cp).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var res []struct {
		OK       bool     `json:"ok"`
		Type     string   `json:"type"`
		OnDemand float64  `json:"onDemand"`
		Spot     float64  `json:"spot"`
		Job      float64  `json:"job"`
		Run      *float64 `json:"run"`
		RunJob   *float64 `json:"runJob"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for i, c := range cases {
		r := res[i]
		var od, spot float64
		ok := false
		for _, s := range b.Shapes(c.Region, "") {
			if s.Family == c.Family && s.CPU == c.CPU && s.GB == c.GB {
				od, spot, ok = s.OnDemand, s.Spot, true
			}
		}
		if !ok {
			od, spot, ok = b.CustomPrice(c.Region, c.Family, c.CPU, c.GB)
		}
		if r.OK != ok {
			t.Errorf("%+v: js ok %v, go ok %v", c, r.OK, ok)
			continue
		}
		if !ok {
			continue
		}
		approx(t, r.Type+" on-demand", r.OnDemand, od)
		approx(t, r.Type+" spot", r.Spot, spot)
		disk := BootDiskGB * b.disk(c.Region, defaultDisk(c.Family))
		approx(t, r.Type+" job", r.Job, JobCost(spot, disk, c.Sec))
		if c.CPU == 2 && c.GB == 4 {
			if r.Run == nil || r.RunJob == nil {
				t.Fatalf("%s: no Cloud Run cost", r.Type)
			}
			rr := b.Run[c.Region]
			approx(t, "run", *r.Run, b.runRequestCost(rr, 2, 4, c.Sec))
			approx(t, "run job", *r.RunJob, RunJobBilledSec(c.Sec)*(2*rr.JobCPU+4*rr.JobGB))
		}
	}
}

func TestWriteCalculator(t *testing.T) {
	b := fixtureBook(t)
	var buf bytes.Buffer
	if err := WriteCalculator(&buf, b); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	for _, bad := range []string{"/*DATA*/", "/*CALC*/", "http://", "https://", "<link", "src="} {
		if strings.Contains(s, bad) {
			t.Errorf("calculator has %q (it must be self-contained)", bad)
		}
	}
	for _, want := range []string{"DO NOT EDIT", `"date":"2026-11-22"`, `"us-central1"`, "prefers-color-scheme: dark",
		"function customOK", "name=\"viewport\""} {
		if !strings.Contains(s, want) {
			t.Errorf("calculator has no %q", want)
		}
	}
}
