// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package carbon

import (
	"math"
	"testing"
	"time"
)

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-3*math.Max(1, math.Abs(want)) {
		t.Errorf("%s = %.6f, want %.6f", name, got, want)
	}
}

// The example of docs/optimize.md: a 10-minute job on c4d-standard-4
// (AMD Turin, 4 vCPUs, 15 GB) at 50 % CPU use.
func TestEstimateExample(t *testing.T) {
	in := Input{Region: "us-central1", MachineType: "c4d-standard-4", CPUPlatform: "AMD Turin",
		VCPUs: 4, MemGB: 15, Duration: 10 * time.Minute, CPUUtil: 0.5, GPUUtil: -1}
	e, ok := Compute(in)
	if !ok {
		t.Fatal("no estimate")
	}
	// CPU: 4 x (0.27 + 0.5 x (1.36 - 0.27)) = 3.26 W; memory 15 x 0.392 =
	// 5.88 W; PUE 1.11 (us-central1); 1/6 h.
	near(t, "cpu_wh", e.CPUWh, 3.26/6)
	near(t, "mem_wh", e.MemWh, 5.88/6)
	near(t, "wh", e.Wh, (3.26+5.88)*1.11/6)
	near(t, "co2e_g", e.CO2eG, (3.26+5.88)*1.11/6*431.95/1000)
	if e.CPU != "amd_epyc_5th_gen" || e.Util != UtilMeasured || e.PUE != 1.11 || e.CFEPct != 88 || e.GridYear != GridYear {
		t.Errorf("estimate %+v", e)
	}
	in.Region = "europe-west1"
	be, _ := Compute(in)
	near(t, "europe-west1 co2e_g", be.CO2eG, (3.26+5.88)*1.09/6*126.43/1000)
	if be.CO2eG >= e.CO2eG/3 {
		t.Errorf("europe-west1 %.3f g, us-central1 %.3f g", be.CO2eG, e.CO2eG)
	}
}

// The CPU coefficients: the platform first, then the family, then the
// median of Cloud Carbon Footprint.
func TestCPUCoefficients(t *testing.T) {
	for _, c := range []struct{ platform, mt, want string }{
		{"Intel Ice Lake", "n2-standard-4", "icelake"},
		{"Intel Cascade Lake", "n2-standard-4", "cascade_lake"},
		{"Intel Sapphire Rapids", "c3-standard-4", "sapphire_rapids"},
		{"Intel Emerald Rapids", "c4-standard-4", "emerald_rapids"},
		{"Intel Granite Rapids", "c4-standard-4", "granite_rapids"},
		{"AMD Rome", "n2d-standard-4", "amd_epyc_2nd_gen"},
		{"AMD Milan", "n2d-standard-4", "amd_epyc_3rd_gen"},
		{"AMD Genoa", "c3d-standard-4", "amd_epyc_4th_gen"},
		{"", "c3d-standard-4", "amd_epyc_4th_gen"},
		{"", "n2d-standard-4", "amd_epyc_3rd_gen"},
		{"", "n4d-standard-4", "amd_epyc_5th_gen"},
		{"", "c4-standard-8", "emerald_rapids"},
		{"", "t2d-standard-4", "amd_epyc_3rd_gen"},
		{"Google Axion", "c4a-standard-4", "median"},
		{"", "e2-standard-2", "median"},
		{"", "", "median"},
	} {
		if got := cpuCoeff(c.platform, c.mt); got.Name != c.want {
			t.Errorf("cpuCoeff(%q, %q) = %s, want %s", c.platform, c.mt, got.Name, c.want)
		}
	}
}

// No CPU use: the CCF default of 50 %. A GPU job adds the GPU watts.
func TestEstimateDefaultsAndGPU(t *testing.T) {
	in := Input{Region: "us-east1", MachineType: "g2-standard-8", VCPUs: 8, MemGB: 32, Duration: time.Hour,
		CPUUtil: -1, GPUKind: "l4", GPUs: 1, GPUUtil: -1}
	e, ok := Compute(in)
	if !ok {
		t.Fatal("no estimate")
	}
	if e.Util != UtilDefault {
		t.Errorf("util %q", e.Util)
	}
	near(t, "gpu_wh", e.GPUWh, 8.64+0.5*(73.44-8.64))
	// g2 is Cascade Lake in CCF.
	near(t, "cpu_wh", e.CPUWh, 8*(0.69+0.5*(3.75-0.69)))
	near(t, "wh", e.Wh, (e.CPUWh+e.MemWh+e.GPUWh)*1.1)
}

// A region that is not in the table gives no estimate; a job without a
// time or a shape gives none.
func TestEstimateUnknown(t *testing.T) {
	for _, in := range []Input{
		{Region: "home-lab", VCPUs: 4, MemGB: 8, Duration: time.Minute, CPUUtil: 0.5},
		{Region: "us-central1", VCPUs: 0, MemGB: 8, Duration: time.Minute, CPUUtil: 0.5},
		{Region: "us-central1", VCPUs: 4, MemGB: 8, Duration: 0, CPUUtil: 0.5},
	} {
		if e, ok := Compute(in); ok {
			t.Errorf("Compute(%+v) = %+v, want none", in, e)
		}
	}
}

func TestRegionFromZone(t *testing.T) {
	for z, want := range map[string]string{"us-central1-a": "us-central1", "europe-west1-b": "europe-west1", "": "", "x": ""} {
		if got := RegionOf(z); got != want {
			t.Errorf("RegionOf(%q) = %q, want %q", z, got, want)
		}
	}
}

// The table has the regions of Google and their values.
func TestGridTable(t *testing.T) {
	g, ok := GridOf("europe-north2")
	if !ok || g.GCO2eKWh != 19.39 || g.CFEPct != 100 {
		t.Errorf("europe-north2 = %+v, %v", g, ok)
	}
	if len(grid) < 40 {
		t.Errorf("only %d regions", len(grid))
	}
}

// Details is the object of job.timeline (details.carbon).
func TestDetails(t *testing.T) {
	e, _ := Compute(Input{Region: "us-central1", MachineType: "c4d-standard-4", VCPUs: 4, MemGB: 15,
		Duration: 10 * time.Minute, CPUUtil: 0.5, GPUUtil: -1})
	d := e.Details()
	for _, k := range []string{"method", "estimate", "wh", "co2e_g", "region", "grid_g_kwh", "grid_year", "cfe_pct", "pue", "cpu", "util_pct", "util"} {
		if _, ok := d[k]; !ok {
			t.Errorf("details: no %s: %v", k, d)
		}
	}
	if d["estimate"] != true || d["method"] != Method {
		t.Errorf("details %v", d)
	}
	if _, ok := d["gpu_wh"]; ok {
		t.Errorf("a job without a GPU has gpu_wh: %v", d)
	}
}
