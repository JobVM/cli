// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

// Auto mode (docs/auto-mode.md): a goal for each job, and limits.
//
//	jobvm/optimize=cost|speed|availability|balanced|off
//	jobvm/max-start=60s   a limit on the expected start time
//	jobvm/max-cost=0.05   a limit on the expected cost of the job in USD
//	jobvm/expected=15m    the expected job time (else the history of the job)
//
// The launcher applies the goal (internal/launcher/optimize.go). The
// labels package only reads and checks the values.

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The goals of the optimize= key.
const (
	OptimizeCost         = "cost"
	OptimizeSpeed        = "speed"
	OptimizeAvailability = "availability"
	OptimizeBalanced     = "balanced"
	// OptimizeOff turns off the install default (optimize_default) for
	// one job. The plan then uses the spot strategy as before.
	OptimizeOff = "off"
)

// Goals are the goals of auto mode, without "off".
var Goals = []string{OptimizeCost, OptimizeSpeed, OptimizeAvailability, OptimizeBalanced}

// Limits of the auto mode values.
const (
	MinMaxStart = 5 * time.Second
	MaxMaxStart = time.Hour
	MinExpected = 10 * time.Second
	MaxExpected = 24 * time.Hour
	MaxMaxCost  = 1000.0 // USD per job
)

// ParseOptimize reads an optimize= value. An empty value is an error;
// "none" and "false" are the same as "off".
func ParseOptimize(v string) (string, error) {
	switch x := strings.ToLower(strings.TrimSpace(v)); x {
	case "off", "none", "false", "no":
		return OptimizeOff, nil
	default:
		if slices.Contains(Goals, x) {
			return x, nil
		}
	}
	return "", fmt.Errorf("labels: optimize must be one of %v or off, got %s", Goals, quoted(v))
}

// Goal returns the auto mode goal of the job, or "" for no auto mode.
// def is the install default (optimize_default; "" means off). The
// install default applies only to a job that sets no spot strategy, so
// that spot= (and the RunsOn values spot=price-capacity-optimized and
// spot=lowest-price) keep their meaning. An optimize= label always
// applies.
func (s Spec) Goal(def string) string {
	switch {
	case s.Optimize == OptimizeOff:
		return ""
	case s.Optimize != "":
		return s.Optimize
	case def == "" || def == OptimizeOff:
		return ""
	case s.SpotStrategy != "" || !s.Spot || !s.Fallback:
		return ""
	}
	return def
}

// parseDurationValue reads "60s", "15m", "1h30m" or a number of seconds.
func parseDurationValue(k, v string, lo, hi time.Duration) (time.Duration, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	d, err := time.ParseDuration(v)
	if err != nil {
		n, nerr := strconv.Atoi(v)
		if nerr != nil {
			return 0, fmt.Errorf("labels: %s must be a duration such as 60s or 15m, got %s", k, quoted(v))
		}
		d = time.Duration(n) * time.Second
	}
	if d < lo || d > hi {
		return 0, fmt.Errorf("labels: %s must be from %s to %s, got %s", k, lo, hi, quoted(v))
	}
	return d, nil
}

// parseCost reads a max-cost= value in USD: "0.05" or "$0.05".
func parseCost(k, v string) (float64, error) {
	x, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(v), "$"), 64)
	if err != nil || x <= 0 || x > MaxMaxCost {
		return 0, fmt.Errorf("labels: %s must be a USD amount above 0 and at most %g, got %s", k, MaxMaxCost, quoted(v))
	}
	return x, nil
}
