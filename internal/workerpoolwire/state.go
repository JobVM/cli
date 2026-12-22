// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jobvm/cli/provider"
)

// The states of an offer.
const (
	OfferOpen    = "open"    // waits for a claim
	OfferClaimed = "claimed" // a worker took it; the lease runs
	OfferStarted = "started" // the worker started the runner
)

// Offer is a launch offer as the control plane keeps it. It never holds
// the JIT config: the control plane makes the JIT config at the claim and
// sends it only in the claim answer.
type Offer struct {
	ID    string  `json:"id"`
	Pool  string  `json:"pool"`
	JobID int64   `json:"job_id"`
	Repo  string  `json:"repo"`
	Spec  JobSpec `json:"spec"`
	// Task is the launch task of the job (server.JobTask as JSON). The
	// control plane uses it to make the JIT config and to move the job.
	Task       json.RawMessage `json:"task"`
	State      string          `json:"state"`
	Created    time.Time       `json:"created"`
	ClaimBy    time.Time       `json:"claim_by"`
	ClaimedAt  time.Time       `json:"claimed_at,omitzero"`
	LeaseUntil time.Time       `json:"lease_until,omitzero"`
	StartedAt  time.Time       `json:"started_at,omitzero"`
	Worker     string          `json:"worker,omitempty"`
	// Reopened tells that a worker claimed the offer, but the control
	// plane could not make the runner config. The launch task can have
	// seen that claim and ended, so the sweep moves the job when no
	// worker claims the offer again.
	Reopened bool `json:"reopened,omitempty"`
	// RunnerName: controllers before the batch claim wrote it after the
	// claim (a second write). Nothing reads it; the field stays for old state.
	RunnerName string `json:"runner_name,omitempty"`
}

type offerList struct {
	Offers []Offer `json:"offers"`
}

func prefix(env, pool string) string {
	if env == "" {
		env = "production"
	}
	return "workerpools/" + env + "/" + pool
}

// OffersKey is the state store key of the offers of a pool.
func OffersKey(env, pool string) string { return prefix(env, pool) + "/offers" }

// HeartbeatKey is the state store key of the heartbeats of a pool.
func HeartbeatKey(env, pool string) string { return prefix(env, pool) + "/heartbeat" }

// DecodeOffers reads the stored offers of a pool. Empty input gives no
// offers.
func DecodeOffers(b []byte) ([]Offer, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var l offerList
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("worker pool: bad offers record: %w", err)
	}
	return l.Offers, nil
}

// EncodeOffers is the stored form of the offers of a pool.
func EncodeOffers(offers []Offer) ([]byte, error) {
	return json.Marshal(offerList{Offers: offers})
}

// ReadOffers returns the offers of a pool.
func ReadOffers(ctx context.Context, st provider.StateStore, env, pool string) ([]Offer, error) {
	b, _, err := st.Get(ctx, OffersKey(env, pool))
	if err != nil {
		return nil, err
	}
	return DecodeOffers(b)
}

// ReadHeartbeats returns the last heartbeat of each worker of a pool.
func ReadHeartbeats(ctx context.Context, st provider.StateStore, env, pool string) (map[string]HeartbeatRecord, error) {
	b, _, err := st.Get(ctx, HeartbeatKey(env, pool))
	if err != nil || len(b) == 0 {
		return nil, err
	}
	m := map[string]HeartbeatRecord{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("worker pool: bad heartbeat record: %w", err)
	}
	return m, nil
}
