// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestParseGuestCPUModel: the CPU model of the guest (D2 of
// docs/research/data-instrumentation-2026-11.md) is plain text. The
// parser keeps printable ASCII only and cuts it to MaxCPUModel bytes.
func TestParseGuestCPUModel(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Intel(R) Xeon(R) CPU @ 2.20GHz", "Intel(R) Xeon(R) CPU @ 2.20GHz"},
		{"  AMD EPYC 7B13  \n", "AMD EPYC 7B13"},
		{"bad\x00name\x1b[31m", "badname[31m"},
		{"Intel® Xeon", "Intel Xeon"},
		{strings.Repeat("x", 300), strings.Repeat("x", MaxCPUModel)},
		{"", ""},
	} {
		g := ParseGuest(map[string]string{AttrCPU: c.in})
		if g.CPUModel != c.want {
			t.Errorf("ParseGuest(%q).CPUModel = %q, want %q", c.in, g.CPUModel, c.want)
		}
	}
	if g := ParseGuest(nil); g.CPUModel != "" {
		t.Errorf("no attribute: CPUModel = %q", g.CPUModel)
	}
}

// TestParseGuestPreemptNotice: the agent writes jobvm/preempt when GCE
// sends the spot preemption notice (docs/spot-notice.md).
func TestParseGuestPreemptNotice(t *testing.T) {
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	g := ParseGuest(map[string]string{AttrPreempt: "notice=" + itoa(at.UnixMilli()) + " window_s=120"})
	if !g.NoticeAt.Equal(at) || g.NoticeWindowS != 120 {
		t.Errorf("notice %v window %d", g.NoticeAt, g.NoticeWindowS)
	}
	if !g.Preempt {
		t.Error("a notice sets Preempt")
	}
	// A bad time or a window out of range is not trusted.
	g = ParseGuest(map[string]string{AttrPreempt: "notice=5 window_s=9999"})
	if !g.NoticeAt.IsZero() || g.NoticeWindowS != 0 {
		t.Errorf("bad values: notice %v window %d", g.NoticeAt, g.NoticeWindowS)
	}
	g = ParseGuest(map[string]string{AttrPreempt: "notice=" + itoa(at.UnixMilli())})
	if g.NoticeWindowS != 0 || g.NoticeAt.IsZero() {
		t.Errorf("no window: notice %v window %d", g.NoticeAt, g.NoticeWindowS)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
