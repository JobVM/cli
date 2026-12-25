// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import "testing"

func TestCompareTexts(t *testing.T) {
	for _, x := range []struct {
		r                     MarkerCompareRow
		before, after, result string
	}{
		{MarkerCompareRow{Unit: "s", Before: 56.8, After: 34.3, BeforeN: 9, AfterN: 9}, "56.8 s", "34.3 s", "22.5 s shorter"},
		{MarkerCompareRow{Unit: "s", Before: 280, After: 3900, BeforeN: 9, AfterN: 9, Verdict: "regressed"}, "4 min 40 s", "1 h 5 min", "worse, 1 h 0 min longer"},
		{MarkerCompareRow{Unit: "s", Before: 280, After: 280.1, BeforeN: 9, AfterN: 9}, "4 min 40 s", "4 min 40 s", "no difference"},
		{MarkerCompareRow{Unit: "s", Before: 59.97, After: 3599.8, BeforeN: 9, AfterN: 9, Verdict: "no_effect"}, "1 min 0 s", "1 h 0 min", "no clear change"},
		{MarkerCompareRow{Unit: "pct", Before: 66.7, After: 67.1, BeforeN: 9, AfterN: 9}, "66.7 %", "67.1 %", "0.4 points higher"},
		{MarkerCompareRow{Unit: "usd", Before: 0.02, After: 0.01, BeforeN: 9, AfterN: 9, Verdict: "verified"}, "0.0200 USD", "0.0100 USD", "better, 0.0100 USD less"},
		{MarkerCompareRow{Unit: "s", After: 3, AfterN: 9}, "not known", "3.0 s", ""},
	} {
		if b, a := x.r.Texts(); b != x.before || a != x.after || x.r.ResultText() != x.result {
			t.Errorf("%+v: %q, %q, %q", x.r, b, a, x.r.ResultText())
		}
	}
}
