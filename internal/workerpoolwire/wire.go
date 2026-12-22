// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import "time"

// The heartbeat of jobvm-worker and the job spec of an offer. The other
// messages between jobvm-worker and the control plane are in
// internal/workerpool.

// Heartbeat is the body of POST /pools/{pool}/heartbeat. The control
// plane uses it only for placement: a wrong heartbeat can only send jobs
// to this pool, and the claim timeout and the lease move them away again.
type Heartbeat struct {
	Worker    string `json:"worker"`                // a name of the worker host (for logs)
	Version   string `json:"version,omitempty"`     // the jobvm-worker version
	Provider  string `json:"provider,omitempty"`    // the local provider: process, incus, firecracker, qemu
	SlotsFree int    `json:"slots_free"`            // jobs that the worker can start now
	Slots     int    `json:"slots"`                 // all job slots of the worker
	CPUFree   int    `json:"cpu_free,omitempty"`    // free vCPUs; 0 means unknown
	RAMFreeGB int    `json:"ram_free_gb,omitempty"` // free memory in GB; 0 means unknown
	Healthy   bool   `json:"healthy"`
	Reason    string `json:"reason,omitempty"` // why the worker is not healthy
}

// HeartbeatRecord is a heartbeat as the control plane keeps it.
type HeartbeatRecord struct {
	Heartbeat
	At time.Time `json:"at"`
}

// JobSpec is the part of the job spec that a worker needs.
type JobSpec struct {
	CPU         int    `json:"cpu"`
	RAMGB       int    `json:"ram_gb"`
	Arch        string `json:"arch"`
	DiskGB      int    `json:"disk_gb,omitempty"`
	Image       string `json:"image,omitempty"`
	MaxRunHours int    `json:"max_run_hours"`
	// JobGuard is the metadata jobvm-job-guard (agent.JobGuardConfig):
	// the check of the job on the runner. An older worker ignores it.
	JobGuard string `json:"job_guard,omitempty"`
}
