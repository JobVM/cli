// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package compact

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

type part struct {
	Name string
	N    int64
}

type sample struct {
	ID, SHA, Name, URL string
	N                  int
	M                  int64
	F                  float64
	B                  bool
	At                 time.Time
	Phases             map[string]int64
	Health             map[string]float64
	Kinds              map[string]int
	Parts              []part
	Names              []string
	Details            map[string]any
}

func samples(n int) []sample {
	var out []sample
	at := time.Date(2026, 12, 1, 0, 0, 0, 123456789, time.UTC)
	for i := range n {
		out = append(out, sample{ID: fmt.Sprint(9_000_000_000 + i), SHA: fmt.Sprintf("%040x", i*7919), Name: fmt.Sprint("job ", i%5), URL: fmt.Sprintf("gs://b/%d-1/", i),
			N: -i, M: int64(i) << 30, F: float64(i) / 10, B: i%2 == 0, At: at.Add(time.Duration(i) * time.Minute),
			Phases: map[string]int64{"boot": int64(i), "job": 300_000}, Health: map[string]float64{"psi": 1.25, "x": 1.0 / 3}, Kinds: map[string]int{"docs": i},
			Parts: []part{{}, {"a", 1}}, Names: []string{"x", ""},
			Details: map[string]any{"a": 1.5, "b": "text", "c": []any{true, nil, false, map[string]any{"d": 1.0}}, "e": int64(3), "f": 4, "g": []string{"y"}}})
	}
	return append(out, sample{}, sample{ID: "007", SHA: "0A", Names: []string{}, Phases: map[string]int64{}, F: math.Inf(1), M: math.MinInt64, N: math.MaxInt64},
		sample{ID: strings.Repeat("9", 30), Name: strings.Repeat("long ", 400), F: math.Copysign(0, -1), URL: "\xff\x00"}, sample{F: math.MaxFloat64, M: math.MaxInt64, ID: "0", SHA: "18446744073709551615"})
}

// Each value comes back as it was, also after the texts of a field are IDs.
func TestListKeepsValues(t *testing.T) {
	in := samples(2000)
	l := Of(in...)
	l.strs.Done()
	if l.Len() != len(in) {
		t.Fatalf("%d values", l.Len())
	}
	for i, x := range in {
		if got := l.At(i); !reflect.DeepEqual(got, x) {
			t.Fatalf("value %d:\n%+v\n%+v", i, got, x)
		}
	}
	if n := len(l.strs.strs); n > 4*uniqueAfter {
		t.Errorf("%d texts kept: the IDs are in the list of the texts", n)
	}
	l.Append(in[5]) // Done does not end the list
	l.Set(0, in[7])
	if !reflect.DeepEqual(l.At(l.Len()-1), in[5]) || !reflect.DeepEqual(l.At(0), in[7]) || !reflect.DeepEqual(l.At(1), in[1]) {
		t.Error("Append or Set changed another value")
	}
	x := l.At(3)
	x.Phases["boot"] = -1
	if l.At(3).Phases["boot"] != 3 {
		t.Error("a decoded value shares its map with the list")
	}
}

func TestListParts(t *testing.T) {
	l := Of(samples(10)...)
	odd := l.Filter(func(x sample) bool { return x.N%2 != 0 && !x.At.IsZero() })
	if odd.Len() != 5 || odd.At(1).N != -3 || l.Slice(2, 4).Len() != 2 || l.Slice(2, 4).At(1).N != -3 || l.Pick([]int32{9, 0}).At(0).N != -9 {
		t.Errorf("filter %d", odd.Len())
	}
	n := 0
	for range l.All() {
		if n++; n == 3 {
			break
		}
	}
	var zero List[sample]
	if n != 3 || zero.Len() != 0 || len(zero.Values()) != 0 || zero.Filter(func(sample) bool { return true }).Len() != 0 {
		t.Error("an empty list, or a stop of a range")
	}
	a, errA := json.Marshal(odd)
	b, errB := json.Marshal(odd.Values())
	if errA != nil || errB != nil || string(a) != string(b) || len(a) < 100 || l.Bytes() <= odd.Bytes() {
		t.Errorf("JSON %v %v, %d and %d bytes", errA, errB, l.Bytes(), odd.Bytes())
	}
	part := l.Slice(0, 2)
	part.Append(sample{Name: "new"})
	if l.At(2).Name == "new" {
		t.Error("an append to a part changed the list")
	}
}

func TestPlanRefusesATypeItCannotKeep(t *testing.T) {
	type hidden struct{ n int }
	for _, make := range []func(){func() { Of(hidden{1}) }, func() { Of(struct{ P *int }{}) }, func() { Of(struct{ M map[int]string }{}) }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			make()
		}()
	}
}

func BenchmarkAt(b *testing.B) {
	l := Of(samples(100)...)
	b.ReportAllocs()
	for i := range b.N {
		_ = l.At(i % 100)
	}
}
