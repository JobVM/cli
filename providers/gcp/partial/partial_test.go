// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package partial

import (
	"slices"
	"testing"
)

func TestInRegion(t *testing.T) {
	for name, want := range map[string]bool{"us-central1-b": true, "us-central1": true, "us-central11-b": false, "us-east1-b": false, UnknownZone: true} {
		if got := InRegion(name, "us-central1"); got != want {
			t.Errorf("InRegion(%q) = %v", name, got)
		}
	}
}

func TestSilentNames(t *testing.T) {
	p := Page{Unreachables: []string{"zones/us-east1-b", "regions/us-central1"}, Zones: map[string]string{"zones/us-central1-b": "UNREACHABLE", "zones/us-central1-a": "NO_RESULTS_ON_PAGE"}}
	if got := p.Silent(func(z string) bool { return z != "us-east1-b" }); !slices.Equal(got, []string{"us-central1", "us-central1-b"}) {
		t.Errorf("%v", got)
	}
}
