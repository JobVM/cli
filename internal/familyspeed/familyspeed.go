// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package familyspeed is the relative speed table of the machine
// families. The GCE sizer sorts the candidates by the price per unit of
// work (USD per hour divided by the speed). The auto mode of the
// launcher uses the same table for the expected job time.
package familyspeed

// Reference is the reference family: its speed is 1.00.
const Reference = "c3d"

// speed is the relative speed of a 4 vCPU VM of each family for a
// CPU-bound build (the Redis make), c3d = 1.00.
//
// Source of most values: docs/research/machine-families-2026-11-28.md
// (measured 2026-11-28, us-central1, spot, 4 vCPU, n = 5 jobs per cell).
// The value is the c3d Redis time divided by the Redis time of the
// family (p50). The c3d time is 61.6 s: the p50 of all 12 c3d-standard-4
// samples of the study, because c3d varied by 40 %.
//
// t2d, c4 and c3 are not in that study. Their values are the Redis
// ratios of docs/research/build-speed-2026-11.md (measured 2026-11-25,
// c3d 53 s).
//
// A family that is not here has no measurement (for example e2, n1 and
// the GPU families). It gets 1.00 (Of). n4d is here with 1.00 and no
// measurement.
//
// n4a: the section "n4a against c4a" of
// docs/research/machine-families-2026-11-28.md (measured 2026-11-28,
// us-central1, spot, 4 vCPU, n = 10 jobs per cell) gives 0.96 times the
// c4a speed (Redis 38.8 s against 37.3 s; p = 0.17, not significant).
// The value is the c4a value times 0.96: 1.65 x 0.96 = 1.584, rounded
// to 1.58.
var speed = map[string]float64{
	"c3d": 1.00, // AMD Genoa: the reference; Redis 61.6 s (12 samples)
	"c4d": 1.48, // AMD Turin; Redis 41.7 s
	"n2d": 0.91, // AMD Milan; Redis 67.8 s
	"n2":  0.90, // Intel Cascade Lake or Ice Lake; Redis 68.6 s
	"n4":  0.94, // Intel Emerald Rapids; Redis 65.4 s
	"c4a": 1.65, // Google Axion (arm64), 1 core per vCPU; Redis 37.3 s
	"t2a": 1.01, // Ampere Altra (arm64), 1 core per vCPU; Redis 61.2 s
	"t2d": 1.20, // AMD Milan, 1 core per vCPU; build speed study, Redis 44 s against 53 s
	"c4":  0.93, // Intel Emerald Rapids; build speed study, Redis 57 s against 53 s
	"c3":  0.85, // Intel Sapphire Rapids; build speed study, Redis 62 s against 53 s
	// n4d: not measured. 1.00 is a placeholder until the monthly
	// family run measures it
	// (docs/research/machine-families-2026-11-28.md).
	"n4d": 1.00, // AMD Turin (as c4d); not measured
	"n4a": 1.58, // Google Axion (arm64), Neoverse-N3; 0.96 x c4a, Redis 38.8 s (n = 10)
}

// Of returns the relative speed of a family. A family without a
// measurement gets 1.00.
func Of(family string) float64 {
	if s, ok := speed[family]; ok && s > 0 {
		return s
	}
	return 1.0
}
