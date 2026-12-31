// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

// A job that uses little memory on a highmem VM. The same machine family has
// standard types with half of the memory and a lower price.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// StandardGB is the least memory that a guest sees for each vCPU of a
// standard type, in GiB. The nominal value is 4, but c4d-standard-2 has 7 GiB
// and the kernel keeps a part. TestStandardGB compares it with the machine
// catalog.
const StandardGB = 3.3

// standardType is the standard type of the family of a highmem type.
func standardType(mt string, cpu int) (string, bool) {
	m := predefined.FindStringSubmatch(mt)
	if m == nil || !strings.HasSuffix(m[1], "-highmem") {
		return "", false
	}
	return strings.TrimSuffix(m[1], "highmem") + "standard-" + strconv.Itoa(cpu), true
}

// standard puts the smallest standard type that fits in s, when its price is
// known and is lower than the price of the suggestion that s has, or of the
// VM. The vCPU count can stay the same. All jobs of the group must have a
// highmem type.
func (s *Suggestion) standard(js Jobs, use memUse, prices Prices) {
	for j := range js.All() {
		if _, ok := standardType(j.MachineType, 1); !ok {
			return
		}
	}
	zone, spot := js.At(0).Zone, js.At(0).Spot
	now := price(prices, zone, s.MachineType, spot)
	if s.SuggestType != "" {
		now = price(prices, zone, s.SuggestType, spot)
	}
	var cpus []int
	for c := MinCPU; c < s.VCPUs; c *= 2 {
		if s.CoresP95 <= TargetCPU*float64(c) {
			cpus = append(cpus, c)
		}
		if c > s.VCPUs/2 {
			break
		}
	}
	for _, c := range append(cpus, s.VCPUs) {
		nt, _ := standardType(s.MachineType, c)
		p := price(prices, zone, nt, spot)
		if p <= 0 || p >= now || !use.holds(StandardGB*1024*float64(c)) {
			continue
		}
		s.SuggestCPU, s.SuggestType, s.StandardMem = c, nt, true
		s.Notes = slices.DeleteFunc(s.Notes, func(n string) bool { return n == "no_smaller_type" })
		return
	}
}

// typeFor is the suggested type for a job of the group with the type mt.
func (s Suggestion) typeFor(mt string) string {
	f := resize
	if s.StandardMem {
		f = standardType
	}
	nt, _ := f(mt, s.SuggestCPU)
	return nt
}

// standardChange is Change for a standard type. Without ram=, JobVM uses the
// standard type of the family (docs/labels.md).
func (s Suggestion) standardChange() string {
	if s.SuggestCPU == s.VCPUs {
		return fmt.Sprintf("cpu=%d with no ram=", s.VCPUs)
	}
	return fmt.Sprintf("cpu=%d → cpu=%d with no ram=", s.VCPUs, s.SuggestCPU)
}
