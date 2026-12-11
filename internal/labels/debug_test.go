// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

// TestDebugLabel checks the label key debug= (pause on failure,
// docs/debug.md): true gives the default minutes, a number gives that
// many minutes, false gives none.
func TestDebugLabel(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   int
	}{
		{[]string{"jobvm/debug=true"}, DefaultDebugMinutes},
		{[]string{"jobvm/debug=yes"}, DefaultDebugMinutes},
		{[]string{"jobvm/debug=on"}, DefaultDebugMinutes},
		{[]string{"jobvm/debug=false"}, 0},
		{[]string{"jobvm/debug=off"}, 0},
		{[]string{"jobvm/debug=0"}, 0},
		{[]string{"jobvm/debug=1"}, 1},
		{[]string{"jobvm/debug=30"}, 30},
		{[]string{"jobvm/debug=30m"}, 30},
		{[]string{"jobvm", "debug=45"}, 45},
		{[]string{"jobvm/debug=60"}, MaxDebugMinutes},
		{[]string{"jobvm"}, 0},
	} {
		s, err := Parse(tc.labels)
		if err != nil {
			t.Errorf("%v: %v", tc.labels, err)
			continue
		}
		if s.DebugMinutes != tc.want {
			t.Errorf("%v: DebugMinutes %d, want %d", tc.labels, s.DebugMinutes, tc.want)
		}
		// debug= does not set ssh=: the launcher adds the SSH tag only
		// when the install allows it.
		if s.SSH {
			t.Errorf("%v: SSH is on", tc.labels)
		}
	}
}

func TestDebugLabelErrors(t *testing.T) {
	for _, l := range []string{"jobvm/debug=61", "jobvm/debug=-1", "jobvm/debug=abc", "jobvm/debug=", "jobvm/debug=1h"} {
		_, err := Parse([]string{l})
		if err == nil {
			t.Errorf("%s: no error", l)
			continue
		}
		if !strings.Contains(err.Error(), "debug") {
			t.Errorf("%s: error %q does not name the key", l, err)
		}
	}
	// The Windows agent and a serverless task have no pause.
	for _, l := range []string{"jobvm/os=windows/debug=true", "jobvm/runtime=serverless/debug=10"} {
		if _, err := Parse([]string{l}); err == nil || !strings.Contains(err.Error(), "debug=") {
			t.Errorf("%s: error %v", l, err)
		}
	}
}

// TestDebugRunsOn checks that the RunsOn key debug= maps to the same key.
func TestDebugRunsOn(t *testing.T) {
	prev := RunsOnEnabled()
	SetRunsOn(true)
	defer SetRunsOn(prev)
	s, err := Parse([]string{"runs-on=12345/debug=true"})
	if err != nil {
		t.Fatal(err)
	}
	if s.DebugMinutes != DefaultDebugMinutes {
		t.Errorf("DebugMinutes %d", s.DebugMinutes)
	}
	s, err = Parse([]string{"runs-on=12345/debug=false"})
	if err != nil || s.DebugMinutes != 0 {
		t.Errorf("debug=false: %d %v", s.DebugMinutes, err)
	}
}
