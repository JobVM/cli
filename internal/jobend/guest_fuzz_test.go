// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"math"
	"testing"
)

// FuzzGuestAttrs: a job can write each guest attribute of its VM. The
// controller writes the parsed values into events as JSON. So each value
// must be inside its limits, JSON must have a form for it, and a second
// parse of the JSON must give the same value.
func FuzzGuestAttrs(f *testing.F) {
	const maxT = "9223372036854775807"
	for _, s := range []struct {
		kind uint8
		v    string
	}{
		{0, `{"v":1,"n":{"exec_from_shm":2},"ev":[{"t":1700000000000,"k":"exec_from_shm","s":"warn","pid":7,"exe":"/x","step":"a","d":"/dev/shm/x"}],"dropped":1}`},
		{0, `{"v":1,"ev":[{"t":` + maxT + `,"k":"exec_from_shm"}]}`}, // a year above 9999
		{1, `{"v":1,"job":{"psi":{"cpu_some":[1,2]},"dns":{"n":3,"fail":9,"p95_ms":1e300},"tcp":{"n":1,"segs":2}},"steps":[{"step":"a","name":"x"}],"groups":[{"host":"h"},{"host":"h"}]}`},
		{2, `{"v":1,"steps":{"a":"Build","b":" \u0000 "}}`},
		{3, `sig=0123456789abcdef lines=9999999999 shape=error: foo <path> 12 é`},
		{4, `cpu=1 mem=2`},
		{5, `{"v":1}`},
	} {
		f.Add(s.kind, s.v)
	}
	keys := []string{AttrSecurity, AttrHealth, AttrStepNames, AttrErrSig, AttrUsage, AttrProfile, AttrTimeline, AttrFacts, AttrPreempt, AttrCPU, AttrGitLab, AttrGitLabAlive}
	f.Fuzz(func(t *testing.T, kind uint8, v string) {
		key := keys[int(kind)%len(keys)]
		g := ParseGuest(map[string]string{key: v})
		if _, err := json.Marshal(g); err != nil {
			t.Fatalf("%s: JSON has no form for the guest: %v", key, err)
		}
		if s := g.Security; s != nil {
			if len(s.Events) > MaxSecurityEvents || s.Total() > int64(len(SecurityKinds))*maxSecCount {
				t.Fatalf("security events out of bounds: %+v", s)
			}
		}
		if h := g.Health; h != nil {
			sameJSON(t, *h, func(b string) (Health, bool) { return ParseHealth(b, func(string) bool { return true }) })
			for k, x := range h.Flat() {
				if math.IsNaN(x) || math.IsInf(x, 0) || x < 0 {
					t.Fatalf("health value %s = %v", k, x)
				}
			}
		}
		if p, ok := ParseProfile(v); ok && key == AttrProfile {
			sameJSON(t, p, func(b string) (Profile, bool) { return parseProfile(b, 1<<20) })
			for _, limit := range []int{0, 200, 2000} {
				q, _ := ParseProfile(v)
				if fits := q.Fit(limit); fits {
					if b, err := json.Marshal(q); err != nil || len(b) > limit {
						t.Fatalf("Fit(%d) gives %d bytes, %v", limit, len(b), err)
					}
				}
			}
		}
		names := ParseStepNames(v)
		if len(names) > MaxStepNames {
			t.Fatalf("%d step names", len(names))
		}
		for id, n := range names {
			if n == "" || len(n) > MaxStepName || !validStepID(id) {
				t.Fatalf("step name %q = %q", id, n)
			}
		}
		if e := ParseErrSig(v); e != (ErrSig{}) {
			if len(e.Sig) != 16 || len(e.Shape) > MaxErrShape || e.Lines < 0 || e.Lines > maxErrLines {
				t.Fatalf("error signature out of bounds: %+v", e)
			}
			for _, c := range []byte(e.Shape) {
				if c < ' ' || c > '~' {
					t.Fatalf("shape %q has the byte %#x", e.Shape, c)
				}
			}
		}
	})
}

// sameJSON checks that v, written as JSON and parsed again, stays the same.
func sameJSON[T any](t *testing.T, v T, parse func(string) (T, bool)) {
	t.Helper()
	a, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := parse(string(a))
	if !ok {
		t.Fatalf("a parsed value does not parse again: %s", a)
	}
	if b, _ := json.Marshal(w); string(a) != string(b) {
		t.Fatalf("a second parse changes the value:\n%s\n%s", a, b)
	}
}
