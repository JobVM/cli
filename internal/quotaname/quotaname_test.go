// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotaname

import "testing"

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"N2D-CPUS us-central1":                                    "N2D vCPUs, us-central1",
		"N2D_CPUS us-central1":                                    "N2D vCPUs, us-central1",
		"CPUS-PER-VM-FAMILY C4A us-east1":                         "C4A vCPUs, us-east1",
		"C4A_CPUS us-east1":                                       "C4A vCPUs, us-east1",
		"CPUS us-central1":                                        "E2 and N1 vCPUs, us-central1",
		"PREEMPTIBLE-CPUS us-central1":                            "Spot vCPUs, us-central1",
		"INSTANCES us-central1":                                   "Number of VMs, us-central1",
		"HDB-TOTAL-IOPS us-central1-a":                            "Hyperdisk operations, us-central1-a",
		"HDB_TOTAL_GB":                                            "Hyperdisk space",
		"CPUS-ALL-REGIONS":                                        "vCPUs, all regions",
		"NVIDIA-L4-GPUS us-west1":                                 "L4 GPUs, us-west1",
		"PREEMPTIBLE_NVIDIA_T4_GPUS us-west1":                     "Spot T4 GPUs, us-west1",
		"GPUS-PER-GPU-FAMILY NVIDIA_H100 us-west1":                "H100 GPUs, us-west1",
		"2 jobs have no runner: quota N2D_CPUS in us-central1":    "2 jobs have no runner: quota N2D vCPUs, us-central1",
		"N2D_CPUS fits 8 of 10 jobs":                              "N2D vCPUs fits 8 of 10 jobs",
		"below the peak: N2D-CPUS us-east1, C4A_CPUS us-east1":    "below the peak: N2D vCPUs, us-east1 and C4A vCPUs, us-east1",
		"--quota-id=N2D-CPUS-per-project-region":                  "--quota-id=N2D-CPUS-per-project-region",
		"set JOBVM_MAX_VCPUS; the INSTANCES run; needs more CPUS": "set JOBVM_MAX_VCPUS; the INSTANCES run; needs more CPUS",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
		if got := Text(want); got != want {
			t.Errorf("a second call changes %q to %q", want, got)
		}
	}
}
