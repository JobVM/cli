// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the container image can have no zoneinfo files
)

// Cron is a parsed five-field cron expression:
// minute (0-59), hour (0-23), day of month (1-31), month (1-12),
// day of week (0-6, 0 is Sunday; 7 is also Sunday).
// A field is "*", a number, a range "a-b", or a list "a,b", with an
// optional step "/n". When both day fields are not "*", a day matches
// when one of them matches (as in standard cron).
type Cron struct {
	min, hour, dom, month, dow uint64 // bit sets
	domAny, dowAny             bool
}

// ParseCron parses a five-field cron expression.
func ParseCron(s string) (*Cron, error) {
	f := strings.Fields(s)
	if len(f) != 5 {
		return nil, fmt.Errorf("cron %q: need 5 fields (minute hour day month weekday)", s)
	}
	var c Cron
	var err error
	if c.min, err = field(f[0], 0, 59); err != nil {
		return nil, fmt.Errorf("cron %q minute: %w", s, err)
	}
	if c.hour, err = field(f[1], 0, 23); err != nil {
		return nil, fmt.Errorf("cron %q hour: %w", s, err)
	}
	if c.dom, err = field(f[2], 1, 31); err != nil {
		return nil, fmt.Errorf("cron %q day: %w", s, err)
	}
	if c.month, err = field(f[3], 1, 12); err != nil {
		return nil, fmt.Errorf("cron %q month: %w", s, err)
	}
	if c.dow, err = field(f[4], 0, 7); err != nil {
		return nil, fmt.Errorf("cron %q weekday: %w", s, err)
	}
	if c.dow&(1<<7) != 0 {
		c.dow |= 1
	}
	c.domAny, c.dowAny = f[2] == "*", f[4] == "*"
	return &c, nil
}

func field(s string, lo, hi int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(s, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("bad step %q", stepS)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			as, bs, isRange := strings.Cut(rng, "-")
			var err error
			if a, err = strconv.Atoi(as); err != nil {
				return 0, fmt.Errorf("bad value %q", as)
			}
			b = a
			if isRange {
				if b, err = strconv.Atoi(bs); err != nil {
					return 0, fmt.Errorf("bad value %q", bs)
				}
			} else if hasStep {
				b = hi
			}
		}
		if a < lo || b > hi || a > b {
			return 0, fmt.Errorf("%q is out of the range %d-%d", part, lo, hi)
		}
		for i := a; i <= b; i += step {
			bits |= 1 << uint(i)
		}
	}
	return bits, nil
}

// Match tells if the expression matches the minute of t (in the location of t).
func (c *Cron) Match(t time.Time) bool {
	if c.min&(1<<uint(t.Minute())) == 0 || c.hour&(1<<uint(t.Hour())) == 0 || c.month&(1<<uint(t.Month())) == 0 {
		return false
	}
	domOK := c.dom&(1<<uint(t.Day())) != 0
	dowOK := c.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case c.domAny && c.dowAny:
		return true
	case c.domAny:
		return dowOK
	case c.dowAny:
		return domOK
	default:
		return domOK || dowOK
	}
}

// LoadLocation loads an IANA time zone. Empty means UTC.
func LoadLocation(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	return time.LoadLocation(name)
}

// SizeAt returns the pool size at the time now. The last schedule entry
// that matched in the 8 days before now sets the size. When no entry
// matched, the size is Pool.Size.
func (p Pool) SizeAt(now time.Time) int {
	if len(p.Schedule) == 0 {
		return p.Size
	}
	loc, err := LoadLocation(p.Timezone)
	if err != nil {
		return p.Size
	}
	crons := make([]*Cron, len(p.Schedule))
	for i, s := range p.Schedule {
		if crons[i], err = ParseCron(s.Cron); err != nil {
			return p.Size
		}
	}
	t := now.In(loc).Truncate(time.Minute)
	for i := 0; i < 8*24*60; i++ {
		// A later entry wins when two entries match the same minute.
		for j := len(crons) - 1; j >= 0; j-- {
			if crons[j].Match(t) {
				return p.Schedule[j].Size
			}
		}
		t = t.Add(-time.Minute)
	}
	return p.Size
}
