// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

func TestSpotStrategyLabels(t *testing.T) {
	for _, tc := range []struct {
		label          string
		strategy       string // SpotStrategy field
		spot, fallback bool
		effective      string // Strategy("")
	}{
		{"jobvm", "", true, true, StrategySpotFirst},
		{"jobvm/spot=true", StrategySpotFirst, true, true, StrategySpotFirst},
		{"jobvm/spot=false", StrategyOnDemand, false, true, StrategyOnDemand},
		{"jobvm/spot=yes", StrategySpotFirst, true, true, StrategySpotFirst},
		{"jobvm/spot=spot-only", StrategySpotOnly, true, false, StrategySpotOnly},
		{"jobvm/spot=on-demand", StrategyOnDemand, false, true, StrategyOnDemand},
		{"jobvm/spot=Spot-Short", StrategySpotShort, true, true, StrategySpotShort},
		{"jobvm/spot=price-capacity", StrategyPriceCapacity, true, true, StrategyPriceCapacity},
		// The old fallback key keeps its meaning.
		{"jobvm/fallback=false", StrategySpotOnly, true, false, StrategySpotOnly},
		{"jobvm/spot=true/fallback=false", StrategySpotOnly, true, false, StrategySpotOnly},
		{"jobvm/spot=spot-only/fallback=true", StrategySpotFirst, true, true, StrategySpotFirst},
		{"jobvm/spot=false/fallback=false", StrategyOnDemand, false, false, StrategyOnDemand},
	} {
		s, err := Parse([]string{tc.label})
		if err != nil {
			t.Fatalf("%s: %v", tc.label, err)
		}
		if s.SpotStrategy != tc.strategy || s.Spot != tc.spot || s.Fallback != tc.fallback || s.Strategy("") != tc.effective {
			t.Errorf("%s: strategy %q spot %v fallback %v effective %q", tc.label, s.SpotStrategy, s.Spot, s.Fallback, s.Strategy(""))
		}
	}
	if _, err := Parse([]string{"jobvm/spot=cheap"}); err == nil {
		t.Error("unknown strategy accepted")
	}
	// The install default applies only when the job sets no strategy.
	s, _ := Parse([]string{"jobvm"})
	if s.Strategy(StrategyOnDemand) != StrategyOnDemand {
		t.Error("install default ignored")
	}
	s, _ = Parse([]string{"jobvm/spot=true"})
	if s.Strategy(StrategyOnDemand) != StrategySpotFirst {
		t.Error("job strategy must win over the install default")
	}
	// A spec made in code with only the booleans.
	if (Spec{Spot: false, Fallback: true}).Strategy("") != StrategyOnDemand || (Spec{Spot: true}).Strategy("") != StrategySpotOnly {
		t.Error("booleans without a strategy")
	}
}
