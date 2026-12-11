// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

// GitHub-hosted runner prices in USD per minute, Linux only.
//
// Source: https://docs.github.com/en/billing/reference/actions-runner-pricing
// (sections "Standard runners" and "Larger runners"), read 2026-11-21.
// The page gives no effective date.
//
// x64: 1-core actions_linux_slim 0.002, 2-core actions_linux 0.006,
// linux_4_core 0.012, linux_8_core 0.022, linux_16_core 0.042,
// linux_32_core 0.082, linux_64_core 0.162, linux_96_core 0.252.
// arm64: 2-core 0.005, 4-core 0.008, 8-core 0.014, 16-core 0.026,
// 32-core 0.050, 64-core 0.098. GPU: linux_4_core_gpu 0.052 (x64).

// githubSize is one GitHub-hosted runner size.
type githubSize struct {
	CPU    int
	PerMin float64
}

// GitHubPriceDate is the date of the GitHub-hosted price table.
const GitHubPriceDate = "2026-11-21"

var githubX64 = []githubSize{{1, 0.002}, {2, 0.006}, {4, 0.012}, {8, 0.022}, {16, 0.042}, {32, 0.082}, {64, 0.162}, {96, 0.252}}

var githubArm64 = []githubSize{{2, 0.005}, {4, 0.008}, {8, 0.014}, {16, 0.026}, {32, 0.050}, {64, 0.098}}

var githubGPU = []githubSize{{4, 0.052}}

// GitHubPerMinute returns the per-minute price of the smallest GitHub-hosted
// Linux runner with at least cpu vCPUs for the architecture. ok is false
// when GitHub has no such runner (more vCPUs than the largest size, a GPU
// runner bigger than 4 vCPUs, or an unknown architecture). cpu 0 means
// unknown: the 2-vCPU runner.
func GitHubPerMinute(arch string, cpu int, gpu bool) (float64, bool) {
	table := githubX64
	switch {
	case gpu && arch != "arm64":
		table = githubGPU
	case gpu:
		return 0, false
	case arch == "arm64":
		table = githubArm64
	case arch != "" && arch != "x64":
		return 0, false
	}
	if cpu <= 0 {
		cpu = 2
	}
	for _, s := range table {
		if s.CPU >= cpu {
			return s.PerMin, true
		}
	}
	return 0, false
}
