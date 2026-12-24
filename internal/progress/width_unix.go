// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package progress

import (
	"os"

	"golang.org/x/sys/unix"
)

// Width returns the columns of the terminal f. ok is false when f is not
// a terminal (a pipe, a file, /dev/null).
func Width(f *os.File) (columns int, ok bool) {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0, false
	}
	return int(ws.Col), true
}
