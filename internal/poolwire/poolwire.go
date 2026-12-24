// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package poolwire holds the stored form of the pool advice
// (docs/warm-pool.md, "Pool advisor"): the state key, the advice of one
// key, the snapshot, and the write and the read. The controller writes
// the snapshot once an hour (internal/poolpredict). The doctor of the
// jobvm CLI reads it.
//
// The package has only the stored form. The arrival model and the
// advisor stay in internal/poolpredict, so that the jobvm CLI can read
// the advice without them (the design notes).
package poolwire

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jobvm/cli/provider"
)

// Advice is the advice for one key.
type Advice struct {
	Key          string  `json:"key"`
	Enable       bool    `json:"enable"`
	Mode         string  `json:"mode,omitempty"`
	Size         int     `json:"size,omitempty"`
	Hours        string  `json:"hours,omitempty"` // "Mon-Fri 08-18 UTC"
	HoursPerWeek int     `json:"hours_per_week,omitempty"`
	CostUSDMonth float64 `json:"cost_usd_month"` // idle VMs, refills and preemption refills
	// ValueUSDMonth: the waiting time saved, at the value of one waited
	// minute (Snapshot.MinuteUSD).
	ValueUSDMonth float64 `json:"value_usd_month"`
	GainP50S      float64 `json:"gain_p50_s"`
	GainP90S      float64 `json:"gain_p90_s"`
	JobsPerWeek   float64 `json:"jobs_per_week"`
	Weeks         int     `json:"weeks"`
	NoPoolP90S    float64 `json:"no_pool_p90_s"`
	Measured      bool    `json:"measured"` // NoPoolP90S is from the history of the key
	Reason        string  `json:"reason,omitempty"`
}

// Text is the one-line advice.
func (a Advice) Text() string {
	if !a.Enable {
		return fmt.Sprintf("%s: no pool (%s)", a.Key, a.Reason)
	}
	return fmt.Sprintf("%s: enable a pool of %d in mode %s during %s; expected cost %.2f USD/month; expected p90 start gain %.0f s",
		a.Key, a.Size, a.Mode, a.Hours, a.CostUSDMonth, a.GainP90S)
}

// Snapshot is the stored advice (AdviceKey).
type Snapshot struct {
	At     time.Time `json:"at"`
	Advice []Advice  `json:"advice"`
	// MinuteUSD is the value of one waited minute that the advice used.
	MinuteUSD float64 `json:"minute_usd"`
	// Limits are the pools that max_usd_month makes smaller.
	Limits []Limit `json:"limits,omitempty"`
}

// Limit is one pool that max_usd_month makes smaller than its size.
type Limit struct {
	Pool        string  `json:"pool"`
	Size        int     `json:"size"`  // the largest size of the settings
	Limit       int     `json:"limit"` // the VMs that max_usd_month allows
	MaxUSDMonth float64 `json:"max_usd_month"`
	SizeUSD     float64 `json:"size_usd_month"` // the smallest max_usd_month that allows Size VMs
}

// Text is the one-line reason.
func (l Limit) Text() string {
	return fmt.Sprintf("pool %s: max_usd_month %.2f allows %d of %d VMs; %d VMs need max_usd_month %.2f or more",
		l.Pool, l.MaxUSDMonth, l.Limit, l.Size, l.Size, l.SizeUSD)
}

// EnvName is the environment name in a state key. Empty is
// "production".
func EnvName(env string) string {
	if env == "" {
		return "production"
	}
	return env
}

// AdviceKey is the state store key of the advice of an environment.
func AdviceKey(env string) string { return "pool/" + EnvName(env) + "/advice" }

// WriteAdvice stores the advice snapshot (AdviceKey).
func WriteAdvice(ctx context.Context, st provider.StateStore, env string, s Snapshot) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return provider.UpdateState(ctx, st, AdviceKey(env), func([]byte) ([]byte, error) { return b, nil })
}

// ReadAdvice reads the advice snapshot. A missing key gives ok false.
func ReadAdvice(ctx context.Context, st provider.StateStore, env string) (s Snapshot, ok bool, err error) {
	raw, _, err := st.Get(ctx, AdviceKey(env))
	if err != nil || len(raw) == 0 {
		return s, false, err
	}
	err = json.Unmarshal(raw, &s)
	return s, err == nil, err
}
