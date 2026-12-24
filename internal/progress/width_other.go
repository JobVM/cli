// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin && !windows

package progress

import "os"

// Width tells that f is not a terminal: this system has no progress line.
func Width(*os.File) (columns int, ok bool) { return 0, false }
