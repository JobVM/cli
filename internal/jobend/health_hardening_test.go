// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"math"
	"testing"
)

func TestHealthTCPClampsSupersededAndIPv6Lost(t *testing.T) {
	h := HealthOut{
		TCP: &HealthTCP{
			N:          5,
			Superseded: math.MaxUint64,
			IPv6Lost:   math.MaxUint64,
		},
	}
	h.clean()
	if h.TCP.Superseded != 5 || h.TCP.IPv6Lost != 5 {
		t.Fatalf("got Superseded=%d IPv6Lost=%d, want 5, 5", h.TCP.Superseded, h.TCP.IPv6Lost)
	}
}
