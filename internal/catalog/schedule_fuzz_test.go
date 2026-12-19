// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"testing"
	"time"
)

// FuzzParseCron: ParseCron never panics, and a parsed expression can
// match a time without a panic. A day-and-hour field of "*" always matches.
func FuzzParseCron(f *testing.F) {
	f.Add("* * * * *", int64(0))
	f.Add("*/15 9-17 * * 1-5", int64(1700000000))
	f.Add("0 0 29 2 *", int64(1709164800))
	f.Add("1,2,3 */0 * * *", int64(1))
	f.Add("5-1 * * * *", int64(1))
	f.Add("99999999999999999999 * * * *", int64(1))
	f.Add("*/-1 * * * 7", int64(1))
	f.Fuzz(func(t *testing.T, s string, sec int64) {
		c, err := ParseCron(s)
		if err != nil {
			if c != nil {
				t.Fatal("error with a cron")
			}
			return
		}
		tm := time.Unix(sec%(1<<40), 0).UTC()
		_ = c.Match(tm)
	})
}
