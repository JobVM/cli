// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

// TestEBPFDefaults: the eBPF plugin is on by default for Linux VM jobs
// (Terraform ebpf_default = true). The labels turn it off per job.
func TestEBPFDefaults(t *testing.T) {
	for _, c := range []struct {
		label         string
		onDefault     bool // install default on (ebpf_default = true)
		onDefaultOff  bool // install default off
		noTelemetry   bool
		parseRefusals bool
	}{
		{label: "jobvm", onDefault: true},
		{label: "jobvm/cpu=4/arch=arm64", onDefault: true},
		{label: "jobvm/isolation=strict", onDefault: true}, // the plugin runs as root; the job cannot stop it
		{label: "jobvm/extras=ebpf", onDefault: true, onDefaultOff: true},
		{label: "jobvm/extras=no-ebpf"},
		{label: "jobvm/extras=ebpf+no-ebpf"}, // the opt-out wins
		{label: "jobvm/extras=no-telemetry", noTelemetry: true},
		{label: "jobvm/extras=tmpfs+no-telemetry+otel", noTelemetry: true},
		{label: "jobvm/os=windows"},
		{label: "jobvm/runtime=serverless"},
		{label: "jobvm/runtime=serverless/extras=no-telemetry", noTelemetry: true},
		{label: "jobvm/os=windows/extras=ebpf", parseRefusals: true},
		{label: "jobvm/runtime=serverless/extras=ebpf", parseRefusals: true},
	} {
		s, err := Parse([]string{c.label})
		if c.parseRefusals {
			if err == nil {
				t.Errorf("%s: accepted", c.label)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := s.EBPFOn(true); got != c.onDefault {
			t.Errorf("%s: EBPFOn(true) = %v", c.label, got)
		}
		if got := s.EBPFOn(false); got != c.onDefaultOff {
			t.Errorf("%s: EBPFOn(false) = %v", c.label, got)
		}
		if s.Extras.NoTelemetry != c.noTelemetry {
			t.Errorf("%s: NoTelemetry = %v", c.label, s.Extras.NoTelemetry)
		}
	}
}

func TestRunsOnTelemetryExtras(t *testing.T) {
	s, err := Parse([]string{"runs-on=1/runner=2cpu-linux-x64/extras=no-ebpf+no-telemetry"})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Extras.NoEBPF || !s.Extras.NoTelemetry || s.EBPFOn(true) {
		t.Errorf("extras %+v", s.Extras)
	}
}
