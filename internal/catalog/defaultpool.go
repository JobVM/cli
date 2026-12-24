// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

// The default hot pool of a small install (Terraform pool_default,
// docs/warm-pool.md "Default hot pool"). It is a warm pool in mode hot
// for the jobs of one plain label: by default the label that the most
// jobs used in the last two weeks. It runs 1 or 2 VMs during the working
// hours of the install time zone and has 0 VMs at night and on the days
// off. It is the same pool code as a preset pool (internal/pool): the
// catalog only makes a PoolDef with a schedule.
//
// A job uses the pool when it names no preset, fleet or repository
// runner, and its spec is the same as the spec of the pool label. A job
// with another label, or with one more key, gets a new VM as before.

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/jobvm/cli/internal/labels"
)

// DefaultPoolName is the pool name of the default hot pool (the VM label
// jobvm-pool). The names of the other pools start with "runner-" or
// "fleet-", so they cannot be the same.
const DefaultPoolName = "default"

// The defaults and the limits of DefaultPool.
const (
	DefaultPoolMaxSize = 2
	DefaultPoolHours   = "8-18"
	DefaultPoolDays    = "1-5"
)

// DefaultPool is the setting of the default hot pool (catalog key
// default_pool). Terraform writes it only when pool_default.enabled is
// true, so an older controller still reads the catalog.
type DefaultPool struct {
	Size int `json:"size"` // 1 or 2 running VMs in the working hours
	// Labels is the label of the jobs that the pool serves, without the
	// "jobvm/" prefix, for example "cpu=4". Empty: the label that the
	// most jobs used (SetDefaultPoolLabels); until the controller knows
	// it, the label defaults ("runs-on: jobvm").
	Labels   string `json:"labels,omitempty"`
	Timezone string `json:"timezone,omitempty"` // IANA name; default UTC
	// Hours is "START-END" in whole hours of the time zone: the pool
	// starts at START:00 and goes to 0 at END:00. Default "8-18".
	Hours string `json:"hours,omitempty"`
	// Days is the cron day-of-week field of the working days (0 or 7 is
	// Sunday). Default "1-5" (Monday to Friday).
	Days        string  `json:"days,omitempty"`
	Spot        bool    `json:"spot,omitempty"`
	MaxUSDMonth float64 `json:"max_usd_month,omitempty"`
}

// defaultPoolState is the label that the controller picked for a
// default pool without Labels. It is not in the JSON.
type defaultPoolState struct {
	mu     sync.Mutex
	labels string
}

// hours returns the start and the end hour.
func (d *DefaultPool) hours() (start, end int, err error) {
	h := d.Hours
	if h == "" {
		h = DefaultPoolHours
	}
	a, b, ok := strings.Cut(h, "-")
	if !ok {
		return 0, 0, fmt.Errorf("default pool hours %q: want START-END, for example 8-18", h)
	}
	start, err1 := strconv.Atoi(strings.TrimSpace(a))
	end, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || start < 0 || end > 24 || start >= end {
		return 0, 0, fmt.Errorf("default pool hours %q: want START-END with 0 <= START < END <= 24", h)
	}
	return start, end, nil
}

func (d *DefaultPool) days() string {
	if d.Days == "" {
		return DefaultPoolDays
	}
	return d.Days
}

func (d *DefaultPool) check() error {
	if d == nil {
		return nil
	}
	if d.Size < 1 || d.Size > DefaultPoolMaxSize {
		return fmt.Errorf("default pool size must be 1 or %d, got %d", DefaultPoolMaxSize, d.Size)
	}
	if d.MaxUSDMonth < 0 {
		return errors.New("default pool max_usd_month must not be negative")
	}
	if _, _, err := d.hours(); err != nil {
		return err
	}
	if _, err := ParseCron("0 0 * * " + d.days()); err != nil {
		return fmt.Errorf("default pool days: %w", err)
	}
	if _, err := LoadLocation(d.Timezone); err != nil {
		return fmt.Errorf("default pool timezone: %w", err)
	}
	if d.Labels != "" {
		if _, err := defaultPoolSpec(d.Labels); err != nil {
			return err
		}
	}
	return nil
}

// Pool returns the warm pool setting: mode hot, Size VMs from START:00
// to END:00 on the working days, 0 VMs else. The schedule code of the
// other pools applies (Pool.SizeAt). END 24 is 00:00 of the next day.
func (d *DefaultPool) Pool() Pool {
	start, end, _ := d.hours()
	off := fmt.Sprintf("0 %d * * %s", end, d.days())
	if end == 24 {
		off = "0 0 * * " + shiftDays(d.days())
	}
	return Pool{
		Size: 0, Mode: "hot", Spot: d.Spot, Timezone: d.Timezone, MaxUSDMonth: d.MaxUSDMonth,
		// The start is the last entry: it wins at 00:00 when the hours are
		// 0-24 (the off entry of the day before is at the same minute).
		Schedule: []Schedule{{Cron: off, Size: 0}, {Cron: fmt.Sprintf("0 %d * * %s", start, d.days()), Size: d.Size}},
	}
}

// shiftDays returns the day-of-week field one day later: the day after
// each working day. It keeps the field when it cannot read it.
func shiftDays(field string) string {
	c, err := ParseCron("0 0 * * " + field)
	if err != nil {
		return field
	}
	var out []string
	for wd := 0; wd < 7; wd++ {
		if c.dow&(1<<uint(wd)) != 0 {
			out = append(out, strconv.Itoa((wd+1)%7))
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// HoursPerWeek returns the hours of the week with Size VMs.
func (d *DefaultPool) HoursPerWeek() int {
	start, end, err := d.hours()
	if err != nil {
		return 0
	}
	c, err := ParseCron("0 0 * * " + d.days())
	if err != nil {
		return 0
	}
	n := 0
	for wd := 0; wd < 7; wd++ {
		if c.dow&(1<<uint(wd)) != 0 {
			n++
		}
	}
	return n * (end - start)
}

// CostUSDMonth returns the estimated idle cost of the pool per month:
// Size VMs x the hours per month (HoursPerMonth) x the price of one running VM per hour
// (the VM, its disk and its external IP; the spot price for a spot pool). The jobs on the
// pool VMs pay their own run time, as on a new VM. The estimate does not
// include the refills after a spot preemption.
func (d *DefaultPool) CostUSDMonth(vmHour float64) float64 {
	return float64(d.Size) * d.Pool().HoursPerMonth() * vmHour
}

// defaultPoolSpec parses the label of the default pool.
func defaultPoolSpec(l string) (labels.Spec, error) {
	l = strings.Trim(strings.TrimSpace(l), "/")
	l = strings.TrimPrefix(strings.TrimPrefix(l, labels.Prefix+"/"), labels.Prefix)
	full := labels.Prefix
	if l = strings.Trim(l, "/"); l != "" {
		full += "/" + l
	}
	s, err := labels.Parse([]string{full})
	if err != nil {
		return s, fmt.Errorf("default pool labels %q: %w", l, err)
	}
	switch {
	case s.Runner != "" || s.Fleet != "" || s.WorkerPool != "":
		return s, fmt.Errorf("default pool labels %q: runner=, fleet= and worker-pool= have their own pools", l)
	case s.IsWindows() || s.IsServerless():
		return s, fmt.Errorf("default pool labels %q: a warm pool runs Linux VMs only", l)
	case s.SSH || s.DebugMinutes > 0 || s.Sticky != "" || s.StickySave != "":
		return s, fmt.Errorf("default pool labels %q: ssh=, debug= and sticky= do not use a warm pool", l)
	}
	if err := s.Validate(); err != nil {
		return s, fmt.Errorf("default pool labels %q: %w", l, err)
	}
	return s, nil
}

// DefaultPoolLabels returns the label that the default pool serves now:
// DefaultPool.Labels, else the label from SetDefaultPoolLabels, else ""
// (the label defaults). ok is false without a default pool.
func (c *Catalog) DefaultPoolLabels() (l string, ok bool) {
	if c.DefaultPool == nil {
		return "", false
	}
	if c.DefaultPool.Labels != "" {
		return c.DefaultPool.Labels, true
	}
	c.defaultPool.mu.Lock()
	defer c.defaultPool.mu.Unlock()
	return c.defaultPool.labels, true
}

// SetDefaultPoolLabels sets the label of a default pool without Labels
// (the most used label, cmd/controller). It returns true when the label
// changed. A label that does not fit a pool (an error of
// defaultPoolSpec) changes nothing.
func (c *Catalog) SetDefaultPoolLabels(l string) (bool, error) {
	if c.DefaultPool == nil || c.DefaultPool.Labels != "" {
		return false, nil
	}
	if _, err := defaultPoolSpec(l); err != nil {
		return false, err
	}
	c.defaultPool.mu.Lock()
	defer c.defaultPool.mu.Unlock()
	if c.defaultPool.labels == l {
		return false, nil
	}
	c.defaultPool.labels = l
	return true, nil
}

// defaultPoolDef returns the PoolDef of the default pool.
func (c *Catalog) defaultPoolDef() (PoolDef, bool) {
	l, ok := c.DefaultPoolLabels()
	if !ok {
		return PoolDef{}, false
	}
	s, err := defaultPoolSpec(l)
	if err != nil {
		return PoolDef{}, false
	}
	return PoolDef{Name: DefaultPoolName, Spec: s, Pool: c.DefaultPool.Pool()}, true
}

// defaultPoolFor tells if the default pool can serve a job with this
// spec: the same spec as the pool label. The controller environment
// (env=) does not change the VM, so it does not count.
func (c *Catalog) defaultPoolFor(s labels.Spec) bool {
	d, ok := c.defaultPoolDef()
	if !ok {
		return false
	}
	s.Env = ""
	return s == d.Spec
}

// LabelKey returns the canonical form of the JobVM label of a job for
// the "most used label" count: the key=value parts after "jobvm/",
// sorted, without env=. ok is false for a job with runner=, fleet= or
// worker-pool= (a preset, a fleet or a worker pool), or with a key that
// rules out a warm pool (os=windows, ssh=, debug=, sticky=,
// runtime=). "" is the plain label "runs-on: jobvm".
func LabelKey(jobLabels []string) (string, bool) {
	if !labels.IsJobVM(jobLabels) {
		return "", false
	}
	var parts []string
	for _, kv := range labels.Parts(jobLabels) {
		k := canonical(kv[0])
		if k == "env" {
			continue
		}
		parts = append(parts, k+"="+kv[1])
	}
	sort.Strings(parts)
	l := strings.Join(parts, "/")
	if _, err := defaultPoolSpec(l); err != nil {
		return "", false
	}
	return l, true
}
