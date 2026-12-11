// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

// OBI (docs/obi.md) is for Linux VM jobs only, and it needs the VM
// telemetry.
func TestOBIOn(t *testing.T) {
	for _, c := range []struct {
		label string
		def   bool
		want  bool
	}{
		{"jobvm", false, false},
		{"jobvm/extras=obi", false, true},
		{"jobvm", true, true},
		{"jobvm/extras=no-obi", true, false},
		{"jobvm/extras=obi+no-obi", false, false}, // the opt-out wins
		{"jobvm/extras=obi+no-telemetry", false, false},
		{"jobvm/os=windows/extras=obi", true, false},
		{"jobvm/runtime=serverless/extras=obi", true, false},
	} {
		s, err := Parse([]string{c.label})
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := s.OBIOn(c.def); got != c.want {
			t.Errorf("%s (default %v): %v, want %v", c.label, c.def, got, c.want)
		}
	}
}
