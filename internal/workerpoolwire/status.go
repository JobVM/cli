// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import (
	"context"
	"time"

	"github.com/jobvm/cli/provider"
)

// PoolStatus is the state of one worker pool, for the metrics and for the
// doctor check gcp.worker-pools. It has no token and no job data.
type PoolStatus struct {
	Pool string
	// Workers is the number of workers with a heartbeat record.
	Workers int
	// HealthyWorkers is the number of workers with a healthy heartbeat
	// in the heartbeat timeout of the pool.
	HealthyWorkers int
	// FreeSlots is the room that the placement sees: the free slots of
	// the healthy workers minus the open offers (Room).
	FreeSlots int
	// The offers of the pool, by state.
	OpenOffers    int
	ClaimedOffers int
	StartedOffers int
	// LastHeartbeat is the newest heartbeat of a worker of the pool,
	// healthy or not. Zero: the pool has no heartbeat record.
	LastHeartbeat time.Time
}

// StatusOf makes the status of a pool from its heartbeats and its offers.
func StatusOf(p PoolConfig, hbs map[string]HeartbeatRecord, offers []Offer, now time.Time) PoolStatus {
	s := PoolStatus{Pool: p.Name, Workers: len(hbs)}
	for _, hb := range hbs {
		if hb.At.After(s.LastHeartbeat) {
			s.LastHeartbeat = hb.At
		}
		if hb.Healthy && now.Sub(hb.At) <= p.HeartbeatMax() {
			s.HealthyWorkers++
		}
	}
	for _, o := range offers {
		switch o.State {
		case OfferOpen:
			s.OpenOffers++
		case OfferClaimed:
			s.ClaimedOffers++
		case OfferStarted:
			s.StartedOffers++
		}
	}
	s.FreeSlots, _ = Room(p, hbs, offers, JobSpec{}, now)
	return s
}

// ReadStatus reads the status of each pool of cfg from the state store
// of the controller environment env. It only reads. The controller (the
// metrics) and the CLI (the doctor) use it with the same keys.
func ReadStatus(ctx context.Context, st provider.StateStore, env string, cfg Config, now time.Time) ([]PoolStatus, error) {
	out := make([]PoolStatus, 0, len(cfg.Pools))
	for _, p := range cfg.Pools {
		hbs, err := ReadHeartbeats(ctx, st, env, p.Name)
		if err != nil {
			return out, err
		}
		offers, err := ReadOffers(ctx, st, env, p.Name)
		if err != nil {
			return out, err
		}
		out = append(out, StatusOf(p, hbs, offers, now))
	}
	return out, nil
}

// Room returns how many jobs of spec s the pool can start now, from the
// heartbeats of its workers and the offers that wait. healthy is false
// when no worker sent a healthy heartbeat in the heartbeat timeout.
func Room(p PoolConfig, hbs map[string]HeartbeatRecord, offers []Offer, s JobSpec, now time.Time) (room int, healthy bool) {
	var newest time.Time
	counted := map[string]time.Time{} // the workers whose free slots are in room
	for name, hb := range hbs {
		if !hb.Healthy || now.Sub(hb.At) > p.HeartbeatMax() {
			continue
		}
		healthy = true
		if hb.At.After(newest) {
			newest = hb.At
		}
		if (hb.CPUFree > 0 && s.CPU > hb.CPUFree) || (hb.RAMFreeGB > 0 && s.RAMGB > hb.RAMFreeGB) {
			continue
		}
		room += max(hb.SlotsFree, 0)
		counted[name] = hb.At
	}
	if !healthy {
		return 0, false
	}
	// An open offer takes a slot. A job that a worker claimed after its
	// last heartbeat is not in the free slots of that heartbeat yet, also
	// when the job started already.
	for _, o := range offers {
		if o.State == OfferOpen {
			room--
			continue
		}
		at, ok := counted[o.Worker]
		if !ok {
			if _, known := hbs[o.Worker]; known {
				continue // the slots of this worker are not in room
			}
			at = newest
		}
		if o.ClaimedAt.After(at) {
			room--
		}
	}
	return max(room, 0), true
}
