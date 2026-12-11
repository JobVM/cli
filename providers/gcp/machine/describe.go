// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package machine

// DefaultDiskType returns the default boot disk type of a family:
// hyperdisk-balanced for the Hyperdisk families, else pd-balanced. An
// unknown family gives pd-balanced.
func DefaultDiskType(family string) string {
	f, ok := Lookup(family)
	if !ok {
		return "pd-balanced"
	}
	return defaultDisk(f)
}

// CPUs returns the vCPUs of a machine type name (predefined or custom),
// or 0 when the name does not tell it (for example a shared-core type).
func CPUs(machineType string) int {
	f, _ := Lookup(FamilyOf(machineType))
	cpu, _ := shapeOf(machineType, f)
	return cpu
}

// RAMGB returns the memory in GiB of a machine type name (predefined or
// custom), or 0 when the name does not tell it.
func RAMGB(machineType string) float64 {
	f, _ := Lookup(FamilyOf(machineType))
	_, ram := shapeOf(machineType, f)
	return ram
}
