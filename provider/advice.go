// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The CapacityAdvisor port: the capacity advice of a cloud for spot VMs
// (docs/capacity-advice.md). The launcher keeps the answers in a cache
// that a background refresh fills. A job never waits for this call.

import (
	"context"
	"errors"
	"time"
)

// ErrAdviceDenied tells that the cloud refused the advice call because
// the controller identity has no permission (GCE: compute.advice.capacity).
var ErrAdviceDenied = errors.New("capacity advice: permission denied")

// AdviceQuery asks for the advice of one machine type in one region.
type AdviceQuery struct {
	Region      string
	Zones       []string // the zones to look at; empty: all zones of the region
	MachineType string
	// Count is the number of spot VMs to ask for. The answer spreads
	// them over the zones (GCE target shape BALANCED).
	Count int
}

// AdviceResult is the answer of one advice call.
type AdviceResult struct {
	// Obtainability is the chance (0.0 to 1.0) to get Count spot VMs now.
	// It is one value for all zones of the answer.
	Obtainability float64
	// EstimatedUptime is the time that most of the VMs run before a
	// preemption. 0: not known.
	EstimatedUptime time.Duration
	// Shards is the number of VMs of the machine type in each zone of
	// the answer. A zone that is not in the map got no VM.
	Shards map[string]int
	// NotOffered are the zones that do not offer the machine type. The
	// cloud then gives no score.
	NotOffered []string
}

// CapacityAdvisor reads the capacity advice of the cloud.
type CapacityAdvisor interface {
	// CapacityAdvice returns the advice for spot VMs. A missing
	// permission gives an error that wraps ErrAdviceDenied.
	CapacityAdvice(ctx context.Context, q AdviceQuery) (AdviceResult, error)
}
