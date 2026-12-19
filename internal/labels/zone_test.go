// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

func TestZoneInRegion(t *testing.T) {
	cases := []struct {
		zone, region string
		want         bool
	}{
		{"us-central1-a", "us-central1", true},
		{"europe-west4-b", "europe-west4", true},
		{"us-east-1a", "us-east-1", true},
		{"eu-central-1c", "eu-central-1", true},
		{"us-east-1-bos-1a", "us-east-1", true},
		{"us-east-1", "us-east-1", false},
		{"us-east-1-", "us-east-1", false},
		{"us-east-1ab", "us-east-1", false},
		{"us-east-1A", "us-east-1", false},
		{"us-east-2a", "us-east-1", false},
		{"us-east10-a", "us-east1", false},
		{"us-east1-a", "us-central1", false},
		{"", "us-east-1", false},
		{"us-east-1a", "", false},
	}
	for _, c := range cases {
		if got := ZoneInRegion(c.zone, c.region); got != c.want {
			t.Errorf("ZoneInRegion(%q, %q) = %v, want %v", c.zone, c.region, got, c.want)
		}
	}
	if _, err := Parse([]string{"jobvm/region=us-east-1/zone=us-east-1a"}); err != nil {
		t.Errorf("AWS zone in region: unexpected error: %v", err)
	}
	if _, err := Parse([]string{"jobvm/region=us-east-1/zone=us-west-2a"}); err == nil {
		t.Error("AWS zone in wrong region: want error")
	}
}
