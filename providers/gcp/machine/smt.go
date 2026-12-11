// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/labels"
)

// The label smt=off ("full cores", labels/smt.go) on Compute Engine.
//
// A family with 2 threads per core (Family.ThreadsPerCore 2): the job
// with cpu=N gets a type with 2N vCPUs and the instance setting
// advancedMachineFeatures.threadsPerCore = 1. The guest sees N vCPUs on
// N cores. GCE bills the 2N vCPUs of the type, and the vCPU quota counts
// them too. Thus the Candidate has CPU = 2N, the price of the 2N type and
// ThreadsPerCore = 1. Measured on c3d and c4d (8 vCPU types,
// docs/research/x64-speed-options-2026-12-05.md). The other families with
// 2 threads per core follow the Compute Engine page "Set the number of
// threads per core"; JobVM did not test them.
//
// A family with 1 thread per core (t2d, t2a, c4a, n4a): each vCPU is a
// core already. smt=off changes nothing: cpu=N gets the N vCPU type.
//
// e2 (ThreadsPerCore 0): JobVM refuses smt=off. The e2 CPU platform is not
// fixed, and JobVM did not test the setting there.

// smtRange returns the vCPU range of the types to look at in family f
// for the spec range lo to hi (hi -1: no upper limit), and the
// threadsPerCore value of the instance (0: the default of the type).
func smtRange(f Family, s labels.Spec, lo, hi int) (blo, bhi, tpc int) {
	if !s.SMTOff || f.ThreadsPerCore != 2 {
		return lo, hi, 0
	}
	if hi > 0 {
		hi *= 2
	}
	return lo * 2, hi, 1
}

// smtFamilies returns the names of the families that accept smt=off.
func smtFamilies() string {
	var n []string
	for name, f := range families {
		if f.ThreadsPerCore > 0 {
			n = append(n, name)
		}
	}
	slices.Sort(n)
	return strings.Join(n, ", ")
}

// errSMT is the error of a family that does not accept smt=off.
func errSMT(family string) error {
	return fmt.Errorf("machine: family %s does not support smt=off; use one of %s", family, smtFamilies())
}

// explicitSMT returns the threadsPerCore value of type= with smt=off.
// cpu is the vCPU count of the type (0: not known, for example a
// shared-core type).
func explicitSMT(machineType string, f Family, known bool, cpu int) (int, error) {
	switch {
	case !known || f.ThreadsPerCore == 0:
		return 0, errSMT(FamilyOf(machineType))
	case f.ThreadsPerCore == 1:
		return 0, nil
	case cpu < 2:
		return 0, fmt.Errorf("machine: type %s has fewer than 2 vCPUs; smt=off needs 2 or more", machineType)
	}
	return 1, nil
}
