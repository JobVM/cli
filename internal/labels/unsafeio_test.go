// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

// D7: unsafe I/O is for Linux VM jobs only.
func TestUnsafeIOOn(t *testing.T) {
	for _, c := range []struct {
		label string
		def   bool
		want  bool
	}{
		{"jobvm", false, false},
		{"jobvm/extras=unsafe-io", false, true},
		{"jobvm", true, true},
		{"jobvm/extras=no-unsafe-io", true, false},
		{"jobvm/extras=unsafe-io+no-unsafe-io", false, false}, // the opt-out wins
		{"jobvm/os=windows/extras=unsafe-io", true, false},
		{"jobvm/runtime=serverless", true, false},
	} {
		s, err := Parse([]string{c.label})
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := s.UnsafeIOOn(c.def); got != c.want {
			t.Errorf("%s (default %v): %v, want %v", c.label, c.def, got, c.want)
		}
	}
}
