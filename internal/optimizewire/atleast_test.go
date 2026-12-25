// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import "testing"

func TestSavingText(t *testing.T) {
	for _, c := range []struct {
		s    Saving
		want string
	}{
		{Saving{Basis: "no_data"}, "not measured"},
		{Saving{Basis: "no_data", Minutes30d: 0.05}, "not measured"},
		{Saving{Basis: "no_data", Minutes30d: 0.06}, "at least 0.1 minutes per 30 days"},
		{Saving{Basis: "no_data", Minutes30d: 12.4, USD30d: 0.014}, "at least 0.01 USD and 12 minutes per 30 days"},
		{Saving{Basis: "no_data", USD30d: 0.004}, "not measured"},
		{Saving{Basis: "no_data", USD30d: 1.2}, "at least 1.20 USD per 30 days"},
		{Saving{Basis: "measured", Minutes30d: 40}, "40 minutes per 30 days"},
		{Saving{Basis: "measured", Minutes30d: 1}, "1 minute per 30 days"},
		{Saving{Basis: "measured", USD30d: 1.2}, "1.20 USD per 30 days"},
		{Saving{Basis: "measured", USD30d: 0.004, Minutes30d: 0.4}, "under 0.01 USD and under 1 minute per 30 days"},
		{Saving{Basis: "estimate", CO2eG30d: 120}, "120 g CO2e per 30 days"},
		{Saving{Basis: "estimate", CO2eG30d: 7173}, "7.2 kg CO2e per 30 days"},
		{Saving{Basis: "measured", Minutes30d: 119}, "119 minutes per 30 days"},
		{Saving{Basis: "measured", Minutes30d: 120}, "2 hours per 30 days"},
		{Saving{Basis: "measured", Minutes30d: 20888}, "348 hours per 30 days"},
		{Saving{Basis: "measured"}, "0.00 USD and 0 minutes per 30 days"},
		{Saving{Basis: "upper_bound", Minutes30d: 214, USD30d: 0.14}, "0.14 USD and 3.6 hours per 30 days"},
	} {
		if got := c.s.Text(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.s, got, c.want)
		}
	}
}
