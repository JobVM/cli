// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quantile

import (
	"cmp"
	"math"
	"slices"
)

// Bin counts the times of one range. The ranges grow by 5 %, so a quantile is
// at most about 3 % wrong, and the bins of days can be added.
type Bin struct {
	B int `json:"b"`
	N int `json:"n"`
}

// Bins are the times of many jobs in seconds, the shortest first.
type Bins []Bin

const binStep = 1.05

func (bs Bins) put(b, n int) Bins {
	i, ok := slices.BinarySearchFunc(bs, b, func(x Bin, b int) int { return cmp.Compare(x.B, b) })
	if ok {
		bs[i].N += n
		return bs
	}
	return slices.Insert(bs, i, Bin{b, n})
}

// Add counts a time. A time of 0 is not known: it does not count.
func (bs Bins) Add(seconds float64) Bins {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return bs
	}
	return bs.put(int(math.Round(math.Log(max(seconds, 0.1))/math.Log(binStep))), 1)
}

// Plus adds the times of more. It does not change more.
func (bs Bins) Plus(more Bins) Bins {
	for _, b := range more {
		bs = bs.put(b.B, b.N)
	}
	return bs
}

// Count is the number of the times.
func (bs Bins) Count() int {
	n := 0
	for _, b := range bs {
		n += b.N
	}
	return n
}

// Quantile is the nearest-rank quantile in seconds; 0 with no time.
func (bs Bins) Quantile(q float64) float64 {
	if len(bs) == 0 {
		return 0
	}
	total := bs.Count()
	if total <= 0 {
		return 0
	}
	var left int
	switch {
	case math.IsNaN(q) || q <= 0:
		left = 1
	case q >= 1:
		left = total
	default:
		left = max(int(math.Ceil(q*float64(total))), 1)
	}
	for _, b := range bs {
		if left -= b.N; left <= 0 {
			return math.Round(math.Pow(binStep, float64(b.B))*10) / 10
		}
	}
	return 0
}
