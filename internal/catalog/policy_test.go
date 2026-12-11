// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import "testing"

func TestPoolPolicyCheck(t *testing.T) {
	for _, tc := range []struct {
		p  Pool
		ok bool
	}{
		{Pool{Size: 2}, true},
		{Pool{Size: 2, Policy: "static"}, true},
		{Pool{Size: 4, Policy: "predictive", MaxUSDMonth: 50}, true},
		{Pool{Size: 2, Policy: "magic"}, false},
		{Pool{Size: 2, MaxUSDMonth: -1}, false},
	} {
		if err := tc.p.check(); (err == nil) != tc.ok {
			t.Errorf("%+v: err %v, want ok %v", tc.p, err, tc.ok)
		}
	}
	if !(Pool{Policy: "predictive"}).Predictive() || (Pool{}).Predictive() {
		t.Error("Predictive")
	}
	c, err := Parse([]byte(`{"presets": {"r": {"labels": "cpu=2", "pool": {"size": 3, "policy": "predictive", "max_usd_month": 20}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Presets["r"].Pool; !p.Predictive() || p.MaxUSDMonth != 20 {
		t.Errorf("parsed pool: %+v", p)
	}
}
