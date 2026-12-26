// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider_test

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestInSilentZone(t *testing.T) {
	for _, tc := range []struct {
		silent, zone string
		want         bool
	}{
		{"us-central1-b", "us-central1-b", true}, {"us-central1-b", "us-central1-a", false}, {"us-central1-b", "", true},
		{"us-central1", "us-central1-a", true}, {"us-central1", "us-central11-a", false}, {"us-east1", "us-central1-a", false},
		{provider.UnknownZone, "us-central1-a", true}, {"us-central1-b", "us-central1-bb", false},
	} {
		if got := provider.InSilentZone(tc.zone, []string{tc.silent}); got != tc.want {
			t.Errorf("silent %q, zone %q: %v", tc.silent, tc.zone, got)
		}
	}
	if provider.InSilentZone("", nil) {
		t.Error("no silent zone covers no VM")
	}
}
