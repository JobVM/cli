// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package release

import "testing"

func TestCheckPathAndVersionHardening(t *testing.T) {
	for _, bad := range []string{".", "a?x=1", "a#frag", "a\\b", "a b"} {
		if err := checkPath(bad); err == nil {
			t.Errorf("checkPath(%q) = nil, want error", bad)
		}
	}
	for _, bad := range []string{" 1.2.3", "1.2.3 ", "1.2.3-a?b=1", "1.2.3-.."} {
		if err := checkVersion(bad); err == nil {
			t.Errorf("checkVersion(%q) = nil, want error", bad)
		}
	}
	if err := checkVersion("1.2.3-rc.1"); err != nil {
		t.Errorf("checkVersion(valid rc) unexpected err: %v", err)
	}
}
