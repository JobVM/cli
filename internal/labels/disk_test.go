// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

func TestDiskClass(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		class  string
		gb     int
	}{
		{[]string{"jobvm/disk=fast"}, DiskFast, 75},
		{[]string{"jobvm/disk=SSD"}, DiskSSD, 75},
		{[]string{"jobvm/disk=standard"}, DiskStandard, 75},
		{[]string{"jobvm/disk=150"}, "", 150},
		// A size and a class: two disk= parts, in any order.
		{[]string{"jobvm/disk=150/disk=fast"}, DiskFast, 150},
		{[]string{"jobvm", "disk=ssd", "disk=200"}, DiskSSD, 200},
		// extras=local-ssd and disk=fast together: the same request.
		{[]string{"jobvm/disk=fast/extras=local-ssd"}, DiskFast, 75},
	} {
		s, err := Parse(tc.labels)
		if err != nil {
			t.Errorf("%v: %v", tc.labels, err)
			continue
		}
		if s.DiskClass != tc.class || s.DiskGB != tc.gb {
			t.Errorf("%v: class %q gb %d, want %q %d", tc.labels, s.DiskClass, s.DiskGB, tc.class, tc.gb)
		}
	}
	for _, tc := range []struct {
		label, want string
	}{
		{"jobvm/disk=quick", "disk must be"},
		{"jobvm/disk=fast/disk-type=pd-ssd", "disk-type="},
		{"jobvm/disk=fast/extras=tmpfs", "tmpfs"},
		{"jobvm/disk=fast/os=windows", "os=windows"},
		{"jobvm/disk=ssd/runtime=serverless", "runtime=serverless"},
	} {
		_, err := Parse([]string{tc.label})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want %q", tc.label, err, tc.want)
		}
	}
	// disk=ssd and disk=standard work on Windows (a boot disk type).
	if _, err := Parse([]string{"jobvm/disk=ssd/os=windows"}); err != nil {
		t.Errorf("windows ssd: %v", err)
	}
}

func TestParseDiskClass(t *testing.T) {
	for in, want := range map[string]string{"fast": DiskFast, "local-ssd": DiskFast, "ssd": DiskSSD, "pd-ssd": DiskSSD,
		"standard": DiskStandard, "balanced": DiskStandard, "": ""} {
		got, err := ParseDiskClass(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := ParseDiskClass("nvme2"); err == nil {
		t.Error("nvme2: no error")
	}
}
