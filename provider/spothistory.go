// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"time"
)

// The spot history of the cloud (D9 of
// docs/research/data-instrumentation-2026-11.md, docs/capacity-advice.md
// "Spot preemption history"): the daily preemption rate of a machine type
// in a zone, and the spot list price in a region.

// SpotHistoryQuery asks for the history of one machine type. Zone empty:
// the region, with the price. Zone set: that zone, the preemption rate
// only.
type SpotHistoryQuery struct {
	Region, Zone, MachineType string
}

// SpotRate is the preemption rate of one interval (one day): the
// preempted spot VMs divided by the spot VMs that stopped in the
// interval, for all customers of the cloud. 0 to 1.
type SpotRate struct {
	Start, End time.Time
	Rate       float64
}

// SpotPrice is the spot list price of one interval, in USD per hour.
type SpotPrice struct {
	Start, End time.Time
	USDHour    float64
}

// SpotHistoryResult is the answer, oldest record first.
type SpotHistoryResult struct {
	Rates  []SpotRate
	Prices []SpotPrice
}

// SpotHistorian reads the spot history of the cloud. A missing permission
// gives an error that wraps ErrAdviceDenied.
type SpotHistorian interface {
	SpotHistory(ctx context.Context, q SpotHistoryQuery) (SpotHistoryResult, error)
}
