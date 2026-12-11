// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/jobend"
)

// vmCounter matches a counter of the cache server on a job VM. Each VM
// writes its own series, and a series lives only minutes. The keyless
// sign counter (jobvm_cache_sign_requests_total) is a controller metric.
var vmCounter = regexp.MustCompile(`jobvm_cache_(type_lookups|bytes|restore_milliseconds|restores|lookups|download_bytes|upload_bytes|block_lists)_total`)

// vmIncrease24h matches increase(...[24h]) on a VM counter.
var vmIncrease24h = regexp.MustCompile(`increase\(` + vmCounter.String() + `(\{[^}]*\})?\[24h\]\)`)

// TestGrafanaVMCounterPanels fails when a Grafana panel on a VM counter
// undercounts in Prometheus or Mimir without a note. Those backends keep
// no start time of an OTLP point, so increase() does not count the first
// sample of each VM series (docs/observability.md, "Counters of
// short-lived VMs"). A 24 h total must use max_over_time(). Each panel
// on a VM counter must say what it counts in its description. The
// Google Cloud files keep increase(): Cloud Monitoring counts from the
// start time of the point.
func TestGrafanaVMCounterPanels(t *testing.T) {
	needSourceRepo(t)
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "dashboards", "grafana", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("dashboards/grafana has no *.json (run python3 dashboards/gen.py)")
	}
	var panels, max24 int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			Panels []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				Targets     []struct {
					Expr string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, p := range d.Panels {
			vm := false
			for _, x := range p.Targets {
				if vmIncrease24h.MatchString(x.Expr) {
					t.Errorf("%s: panel %q: increase(...[24h]) on a VM counter undercounts in Prometheus; use max_over_time: %s", filepath.Base(f), p.Title, x.Expr)
				}
				if vmCounter.MatchString(x.Expr) {
					vm = true
					if strings.Contains(x.Expr, "max_over_time(") {
						max24++
					}
				}
			}
			if vm {
				panels++
				if p.Description == "" {
					t.Errorf("%s: panel %q reads a VM counter and has no description", filepath.Base(f), p.Title)
				}
			}
		}
	}
	if panels < 10 || max24 < 3 {
		t.Errorf("found %d Grafana panels on VM counters and %d max_over_time queries; want at least 10 and 3", panels, max24)
	}
}

// TestGCPVMCounter24h fails when a Google Cloud dashboard does not use
// increase(...[24h]) for the VM 24 h totals. Cloud Monitoring stores a
// counter point with its start time and counts the first point; the
// Grafana form (max_over_time) is not measured there.
func TestGCPVMCounter24h(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile(filepath.Join(moduleDir, "dashboards", "jobvm-cache.json"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(vmIncrease24h.FindAllString(string(b), -1)); n < 3 {
		t.Errorf("terraform/dashboards/jobvm-cache.json has %d increase(...[24h]) on VM counters; want at least 3", n)
	}
	if strings.Contains(string(b), "max_over_time(jobvm_cache_") {
		t.Error("terraform/dashboards/jobvm-cache.json uses max_over_time on a VM counter; the Grafana form is not for Cloud Monitoring")
	}
}

// TestSLODashboardInfraClasses fails when the infrastructure failure
// panel of the SLO dashboards does not select the infrastructure classes
// of jobvm_job_failures_total. The metric has no class "infra".
func TestSLODashboardInfraClasses(t *testing.T) {
	needSourceRepo(t)
	var want []string
	for _, c := range jobend.Classes {
		if c.Infra() {
			want = append(want, string(c))
		}
	}
	sel := regexp.MustCompile(`jobvm_job_failures_total\{class=~\\"([^\\]*)\\"`)
	for _, f := range []string{
		filepath.Join(moduleDir, "dashboards", "jobvm-slo.json"),
		filepath.Join("..", "..", "..", "dashboards", "grafana", "jobvm-slo.json"),
	} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := sel.FindAllStringSubmatch(string(b), -1)
		if len(m) == 0 {
			t.Errorf("%s: no infrastructure failure selector", f)
		}
		for _, x := range m {
			got := strings.Split(x[1], "|")
			slices.Sort(got)
			w := slices.Sorted(slices.Values(want))
			if !slices.Equal(got, w) {
				t.Errorf("%s: classes %v, want %v", f, got, w)
			}
		}
	}
}
