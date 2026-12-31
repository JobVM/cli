// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package carbon

import (
	"math"
	"testing"
	"time"
)

func TestIter47CaseAndFiniteGuards(t *testing.T) {
	est, ok := Compute(Input{
		Region:      "us-central1",
		MachineType: "N2D-standard-2",
		VCPUs:       2,
		MemGB:       math.NaN(),
		Duration:    time.Minute,
		CPUUtil:     math.NaN(),
	})
	if !ok {
		t.Fatal("expected estimate")
	}
	if est.CPU != "amd_epyc_3rd_gen" {
		t.Fatalf("got CPU %q, want amd_epyc_3rd_gen", est.CPU)
	}
	if est.MemWh != 0 || est.Util != UtilDefault {
		t.Fatalf("expected MemWh=0 and UtilDefault, got %+v", est)
	}
	if _, ok := Compute(Input{Region: "us-central1", VCPUs: math.NaN(), Duration: time.Minute}); ok {
		t.Fatal("NaN VCPUs must return false")
	}
}
