// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"errors"
	"fmt"
	"strings"
)

// The key smt= ("full cores", docs/research/x64-speed-options-2026-12-05.md,
// section 7). smt=off asks for one thread per CPU core: the job sees cpu=N
// vCPUs, and each vCPU is a full core. A 4 vCPU GCE type with SMT is 2
// cores with 2 threads each. The 8 vCPU type with 1 thread per core gives
// 4 full cores: the all-thread CPU value was 1.80 times (c3d) and 1.90
// times (c4d) the value of the 4 vCPU type (measured 2026-12-05). The
// cloud bills all 8 vCPUs.
//
// The Sizer of the provider applies it (GCP: machine.Family.ThreadsPerCore).
// smt=on is the default: the key then changes nothing.

// parseSMT reads a smt= value. It returns true for smt=off.
func parseSMT(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "yes", "1":
		return false, nil
	case "off", "false", "no", "0":
		return true, nil
	}
	return false, fmt.Errorf("labels: smt must be on or off, got %q", v)
}

// validateSMT refuses the keys that do not work with smt=off. The
// serverless check is in validateServerless.
//   - os=windows: the license counts the visible vCPUs; not tested.
//   - gpu=: the GPU machine types have a fixed vCPU count.
//   - cpu=auto: the vCPU decision does not know the doubled type.
func (s Spec) validateSMT() error {
	if !s.SMTOff || s.IsServerless() {
		return nil
	}
	switch {
	case s.IsWindows():
		return errors.New("labels: smt=off does not work with os=windows yet (not tested; docs/windows.md)")
	case s.GPU != "":
		return errors.New("labels: smt=off does not work with gpu=")
	case s.CPUAuto:
		return errors.New("labels: smt=off does not work with cpu=auto; use cpu=N")
	}
	return nil
}
