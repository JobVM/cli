// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quantile

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

func TestSorted(t *testing.T) {
	v := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	cases := []struct {
		q    float64
		want int64
	}{{0, 1}, {0.1, 1}, {0.5, 5}, {0.9, 9}, {0.95, 10}, {1, 10}, {2, 10}, {-1, 1}, {math.NaN(), 1}, {math.Inf(1), 10}}
	for _, c := range cases {
		if got := Sorted(v, c.q); got != c.want {
			t.Errorf("Sorted(%v) = %d, want %d", c.q, got, c.want)
		}
	}
	if Sorted([]float64(nil), 0.5) != 0 {
		t.Error("empty")
	}
}

func TestOf(t *testing.T) {
	v := []float64{3, 1, 2}
	if got := Of(v, 0.5); got != 2 {
		t.Errorf("Of = %v", got)
	}
	if v[0] != 3 {
		t.Error("Of changed v")
	}
}

// Of gives the same value as a full sort: random values, many equal
// values, sorted values, NaN and both zeros.
func TestOfIsSorted(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 6000 {
		v := make([]float64, r.IntN(400))
		if i%100 == 0 {
			v = make([]float64, 20000)
		}
		for j := range v {
			switch i % 5 {
			case 0:
				v[j] = r.Float64()
			case 1:
				v[j] = float64(r.IntN(4))
			case 2:
				v[j] = float64(j)
			case 3:
				v[j] = float64(-j)
			default:
				v[j] = []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, 1, r.NormFloat64()}[r.IntN(6)]
			}
		}
		in := slices.Clone(v)
		s := slices.Clone(v)
		slices.Sort(s)
		for _, q := range []float64{0, 0.01, 0.5, 0.95, 1, r.Float64()} {
			got, want := Of(v, q), Sorted(s, q)
			if got != want && !(math.IsNaN(got) && math.IsNaN(want)) {
				t.Fatalf("run %d, %d values, q %v: Of = %v, sorted %v", i, len(v), q, got, want)
			}
		}
		if slices.CompareFunc(v, in, func(a, b float64) int { return int(math.Float64bits(a)>>1) - int(math.Float64bits(b)>>1) }) != 0 {
			t.Fatal("Of changed v")
		}
	}
}

func BenchmarkOf(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	v := make([]float64, 2000)
	for i := range v {
		v[i] = r.Float64()
	}
	for b.Loop() {
		Of(v, 0.5)
	}
}
