// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

func TestValidCacheLabel(t *testing.T) {
	for _, s := range []string{"~/.npm", "~/.npm/_cacache", "ws/node_modules", "ws/*/*/node_modules", "ws", "+", "/opt/hostedtoolcache/*",
		"~/*/node_modules/node_modules/...", "/"} {
		if !ValidCacheLabel(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", "ws/acme", "/home/runner/x", "~/../etc", "node_modules", "~/", "ws/a b", "~/.../x", "~//x"} {
		if ValidCacheLabel(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestCacheUseClean(t *testing.T) {
	p, ok := ParseProfile(`{"v":1,"parts":["cache-use","bogus"],"cache_use":{"restores":2,"bytes":100,"dirs":10,"used":50,"dead_bytes":500,
	  "used_pct":250,"ent":[{"ms":-5,"exit":999,"dirs":4,"used":9,"roots":[{"label":"~/.npm","dirs":2,"used":7,"pct":-3,
	  "kids":[{"label":"x"},{"label":"~/.npm/_cacache","kids":[{"label":"~/.npm"}]}]}]}]}}`)
	if !ok || p.CacheUse == nil {
		t.Fatal("not parsed")
	}
	u := p.CacheUse
	if u.Used != 10 || u.DeadBytes != 100 || u.UsedPct != 100 {
		t.Errorf("totals %+v", u)
	}
	e := u.Ent[0]
	if e.MS != 0 || e.Exit != 255 || e.Used != 4 || e.Roots[0].Used != 2 || e.Roots[0].Pct != 0 {
		t.Errorf("restore %+v", e)
	}
	if k := e.Roots[0].Kids; len(k) != 1 || k[0].Label != "~/.npm/_cacache" || k[0].Kids != nil {
		t.Errorf("kids %+v", k)
	}
	if len(p.Parts) != 1 || p.Parts[0] != "cache-use" {
		t.Errorf("parts %v", p.Parts)
	}
}
