// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

// TestSMT: smt=off sets SMTOff; smt=on and no key leave it off (the
// default). A bad value is an error.
func TestSMT(t *testing.T) {
	for _, c := range []struct {
		label string
		off   bool
	}{
		{"jobvm/cpu=4", false},
		{"jobvm/cpu=4/smt=off", true},
		{"jobvm/cpu=4/smt=OFF", true},
		{"jobvm/cpu=4/smt=false", true},
		{"jobvm/cpu=4/smt=on", false},
		{"jobvm/cpu=4/smt=off/smt=on", false},
		{"jobvm/type=c4d-standard-8/smt=off", true},
		{"jobvm/arch=arm64/cpu=4/smt=off", true},
		{"runs-on=1/cpu=4/family=c7a/smt=off", true}, // not a RunsOn key: the JobVM key stays
	} {
		s, err := Parse([]string{c.label})
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if s.SMTOff != c.off {
			t.Errorf("%s: SMTOff %v", c.label, s.SMTOff)
		}
	}
	if s, err := Parse([]string{"jobvm", "cpu=4", "smt=off"}); err != nil || !s.SMTOff {
		t.Errorf("separate labels: %+v %v", s, err)
	}
	if Defaults().SMTOff {
		t.Error("smt=off is the default")
	}
}

// TestSMTErrors: the keys that do not work with smt=off.
func TestSMTErrors(t *testing.T) {
	for _, c := range []struct{ label, want string }{
		{"jobvm/smt=half", "smt must be on or off"},
		{"jobvm/runtime=serverless/smt=off", "runtime=serverless does not support smt=off"},
		{"jobvm/os=windows/smt=off", "smt=off does not work with os=windows"},
		{"jobvm/gpu=l4/smt=off", "smt=off does not work with gpu="},
		{"jobvm/cpu=auto/smt=off", "smt=off does not work with cpu=auto"},
	} {
		_, err := Parse([]string{c.label})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.label, err, c.want)
		}
	}
	// smt=on is the default: it works with all keys.
	for _, l := range []string{"jobvm/runtime=serverless/smt=on", "jobvm/os=windows/smt=on", "jobvm/cpu=auto/smt=on"} {
		if _, err := Parse([]string{l}); err != nil {
			t.Errorf("%s: %v", l, err)
		}
	}
}
