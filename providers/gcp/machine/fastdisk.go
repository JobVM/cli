// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

// The disk of disk=fast (docs/cost.md "Disk"). The sizer picks the
// fastest storage that the shape has, in this order:
//
//  1. a local NVMe SSD: the -lssd type (c3, c3d, c4, c4a, c4d), or
//     attached 375 GB disks (n1, n2, n2d);
//  2. else, on a Hyperdisk-only family (c4, c4a, c4d, n4, n4a, n4d): a Hyperdisk
//     Balanced boot disk with provisioned IOPS and throughput
//     (Sizer.FastIOPS, Sizer.FastMBps);
//  3. else a pd-ssd boot disk (e2, t2d, t2a, a GPU shape, or a shape of
//     n1, n2, n2d, c3 or c3d without a local SSD shape).
//
// When the candidates of a job have more than one tier, only the best
// tier stays (fastOnly).

import (
	"cmp"
	"fmt"
)

// The defaults of the provisioned Hyperdisk Balanced boot disk of
// disk=fast. The values come from the disk tests of 2026-11
// (docs/research/claims-experiments/e2-e9-cache-disk.md, E9, and
// docs/research/lockyer-compare-2026-11.md, "Follow-up: disk options
// measured"):
//
//   - IOPS: at QD32 the disk gave the provisioned value (14,997 of
//     15,000 on c3d-standard-8; 19,996 of 20,000 on c4d-standard-4). At
//     QD1 more IOPS gave nothing (1,936 at the default, 2,032 at
//     15,000): the network latency (about 450 µs) is the limit there.
//     15,000 is the measured point; 20,000 costs 0.034 USD/h more for
//     33 % more IOPS at QD32 only.
//   - Throughput: 500 MiB/s provisioned gave 419 MB/s (400 MiB/s) on
//     both 4 vCPU machines. The 100 MiB/s above 400 gave nothing, so
//     400 MiB/s is the knee of the measured shapes.
const (
	DefaultFastIOPS = 15000
	DefaultFastMBps = 400
)

// The Hyperdisk Balanced baseline (no charge for performance up to it)
// and the limits of a provisioned value.
const (
	HyperdiskBaseIOPS = 3000
	HyperdiskBaseMBps = 140
	hyperdiskMaxIOPS  = 160000
	hyperdiskMaxMBps  = 2400
)

// The price of Hyperdisk Balanced performance above the baseline in
// USD per month, from the Cloud Billing catalog (us-central1, read
// 2026-11-24; docs/research/lockyer-compare-2026-11.md). The price
// generator does not read these SKUs, so the same price applies in all
// regions. This is a known error of the estimate: it is not a measured
// regional price.
const (
	HyperdiskIOPSMonth = 0.005 // USD per provisioned IOPS-month
	HyperdiskMBpsMonth = 0.04  // USD per provisioned MiB/s-month
)

// HyperdiskPerfHour returns the price in USD per hour of the provisioned
// IOPS and throughput of a Hyperdisk Balanced disk above the baseline.
// 0 or a value at or below the baseline costs nothing.
func HyperdiskPerfHour(iops, mbps int) float64 {
	usd := float64(max(iops-HyperdiskBaseIOPS, 0))*HyperdiskIOPSMonth +
		float64(max(mbps-HyperdiskBaseMBps, 0))*HyperdiskMBpsMonth
	return usd / hoursPerMonth
}

// hoursPerMonth is the average month (365 x 24 / 12).
const hoursPerMonth = 730

// CheckFast checks the provisioned values of the disk=fast Hyperdisk
// disk (Terraform disk_fast_iops and disk_fast_mbps). 0 is the default.
// GCE wants the throughput at least IOPS / 256 and at most IOPS / 4.
func CheckFast(iops, mbps int) error {
	i, m := cmp.Or(iops, DefaultFastIOPS), cmp.Or(mbps, DefaultFastMBps)
	switch {
	case i < HyperdiskBaseIOPS || i > hyperdiskMaxIOPS:
		return fmt.Errorf("machine: disk=fast IOPS must be 0 or %d to %d, got %d", HyperdiskBaseIOPS, hyperdiskMaxIOPS, iops)
	case m < HyperdiskBaseMBps || m > hyperdiskMaxMBps:
		return fmt.Errorf("machine: disk=fast throughput must be 0 or %d to %d MiB/s, got %d", HyperdiskBaseMBps, hyperdiskMaxMBps, mbps)
	case m*256 < i:
		return fmt.Errorf("machine: disk=fast throughput %d MiB/s is below IOPS / 256 (%d IOPS)", m, i)
	case m*4 > i:
		return fmt.Errorf("machine: disk=fast throughput %d MiB/s is above IOPS / 4 (%d IOPS)", m, i)
	}
	return nil
}

// fastPerf returns the provisioned IOPS and throughput of the sizer.
func (z Sizer) fastPerf() (iops, mbps int) {
	return cmp.Or(z.FastIOPS, DefaultFastIOPS), cmp.Or(z.FastMBps, DefaultFastMBps)
}

// The tiers of disk=fast, the best first.
const (
	tierLocalSSD = iota
	tierHyperdisk
	tierPDSSD
)

// fastTier returns the disk=fast tier of a candidate.
func fastTier(c Candidate) int {
	if c.LocalSSDs > 0 {
		return tierLocalSSD
	}
	if f, ok := families[c.Family]; ok && f.Hyperdisk {
		return tierHyperdisk
	}
	return tierPDSSD
}

// FastDisk tells the disk=fast choice of a candidate as a short text
// for docs and the CLI: "local-ssd", "hyperdisk-balanced 15000 IOPS
// 400 MiB/s" or "pd-ssd".
func FastDisk(c Candidate) string {
	switch {
	case c.LocalSSDs > 0:
		return "local-ssd"
	case c.DiskIOPS > 0:
		return fmt.Sprintf("%s %d IOPS %d MiB/s", c.DiskType, c.DiskIOPS, c.DiskMBps)
	}
	return c.DiskType
}
