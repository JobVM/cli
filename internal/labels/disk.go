// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

// Disk classes: the disk= key with a word, not a size (docs/cost.md,
// "Disk"). The provider sizer turns a class into a boot disk type and
// local SSD disks (providers/gcp/machine). The launcher adds the install
// default, auto mode and the sticky disk rule (launcher/disk.go).
//
//	disk=fast      local NVMe SSD for the work dir, /tmp and Docker when
//	               the machine type has one (an -lssd type, or attached
//	               disks on n1, n2, n2d); else on a Hyperdisk-only
//	               family (c4, c4a, c4d, n4, n4a, n4d) a Hyperdisk Balanced
//	               boot disk with provisioned IOPS and throughput; else a
//	               pd-ssd boot disk (providers/gcp/machine/fastdisk.go)
//	disk=ssd       a pd-ssd boot disk
//	disk=balanced  the default: a pd-balanced boot disk (the family
//	               default hyperdisk-balanced on the Hyperdisk families)
//	               with no provisioned performance. The class name is
//	               "standard"; disk=standard is the same. A label with
//	               disk=balanced opts out of the install default
//	               disk_default and of the optimize=speed disk rule.
//
// A job can give a size and a class: jobvm/disk=150/disk=fast.

import (
	"errors"
	"fmt"
	"strings"
)

// The disk classes.
const (
	DiskStandard = "standard"
	DiskSSD      = "ssd"
	DiskFast     = "fast"
)

// DiskBalanced is the label word of DiskStandard (the default class).
const DiskBalanced = "balanced"

// DiskClasses are the accepted label words, the default first.
var DiskClasses = []string{DiskBalanced, DiskStandard, DiskSSD, DiskFast}

// ParseDiskClass reads a disk class. Empty gives empty (no class).
func ParseDiskClass(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return "", nil
	case "standard", "balanced", "pd-balanced", "default":
		return DiskStandard, nil
	case "ssd", "pd-ssd":
		return DiskSSD, nil
	case "fast", "local-ssd", "localssd", "nvme":
		return DiskFast, nil
	}
	return "", fmt.Errorf("labels: disk must be a size in GB or one of %v, got %s", DiskClasses, quoted(v))
}

// validateDisk checks the disk class against the other disk keys.
func (s Spec) validateDisk() error {
	switch {
	case s.DiskClass == "":
		return nil
	case s.DiskType != "":
		return fmt.Errorf("labels: disk=%s and disk-type=%s exclude each other; use one of them", s.DiskClass, quoted(s.DiskType))
	case s.DiskClass == DiskFast && s.Extras.Tmpfs:
		return errors.New("labels: disk=fast and extras=tmpfs exclude each other: both hold the work dir")
	}
	return nil
}
