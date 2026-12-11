// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
)

// SealKeyVersion is one version of the seal key secret.
type SealKeyVersion struct {
	ID      string // GCP: the version number
	Created time.Time
	Enabled bool // false: disabled (a destroyed version is not listed)
}

// SealKeyStore is the versioned seal key secret (GCP: the Secret Manager
// secret NAME-serverless-seal-key). The serverless containers read the
// newest version at their start.
type SealKeyStore interface {
	// Versions returns the versions that are not destroyed, in any order.
	Versions(ctx context.Context) ([]SealKeyVersion, error)
	// Read returns the value of the newest version.
	Read(ctx context.Context) (string, error)
	// ReadVersion returns the value of one version.
	ReadVersion(ctx context.Context, id string) (string, error)
	// Add adds a version with the value. The new version is the newest.
	Add(ctx context.Context, value string) error
	// Destroy destroys one version. Its value is gone for good.
	Destroy(ctx context.Context, id string) error
}

// SealRotation rotates the seal key of the serverless runners
// (docs/cloudrun.md, "Seal key rotation"). The janitor calls Tick.
type SealRotation struct {
	Keys  *SealKeys    // the ring of this controller instance; Tick sets the new ring
	Store SealKeyStore // required
	// Every is the rotation period. Tick adds a version when the newest
	// version is Every minus Slack old or older.
	Every time.Duration
	// Slack lets a janitor tick a little before the full period rotate.
	// 0: 5 min. The janitor runs each 10 min.
	Slack time.Duration
	// Keep is a version that Tick never destroys: Terraform made it, and
	// a destroy would make a plan difference. Its key leaves the ring
	// after 2 rotations, so it opens nothing after that.
	Keep string
	Rand io.Reader        // nil: crypto/rand
	Now  func() time.Time // nil: time.Now
}

// SealTick is the result of one Tick. It has no key and no secret value.
type SealTick struct {
	Rotated   bool
	KeyIDs    []string // the key IDs of the newest ring, the newest first
	Destroyed []string // the version IDs that Tick destroyed
	Age       time.Duration
}

// MinSealRotation is the shortest rotation period. A container must be
// able to read the ring once in each period, and the controller reads
// the secret again each 10 min (SealKeys.TTL).
const MinSealRotation = time.Hour

// Tick adds a new key when the newest version is old, and destroys the
// versions older than the 2 newest. A version that is older than the
// previous one has no key that a new container needs: each version
// holds the full ring. A running container read its ring at its start
// and does not read the secret again.
//
// Two Tick calls at the same time can each add a version. Each call
// rotates the version that it listed (not "latest"), and lists again
// just before the add, so the window is small. When both add, the two
// rings have the same seal key, so no seal fails. Only a container that
// started between the two adds, and that waits for more than one
// period, misses a key. Cloud Scheduler starts one janitor each 10 min.
func (r *SealRotation) Tick(ctx context.Context) (SealTick, error) {
	var res SealTick
	if r.Store == nil {
		return res, errors.New("seal rotation: no store")
	}
	if r.Every < MinSealRotation {
		return res, fmt.Errorf("seal rotation: the period %s is shorter than %s", r.Every, MinSealRotation)
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	slack := r.Slack
	if slack <= 0 {
		slack = 5 * time.Minute
	}
	vs, err := r.versions(ctx)
	if err != nil {
		return res, err
	}
	if len(vs) == 0 {
		return res, errors.New("seal rotation: the secret has no version")
	}
	res.Age = now().Sub(vs[0].Created)
	rotated := false
	if res.Age >= r.Every-slack {
		// Read the version of the list, not "latest". Another janitor run
		// can add a version after the list. A rotation of that new ring
		// moves the seal key on by 2 keys in one period, and the newest
		// ring then has no key for a value that a controller sealed
		// shortly before.
		text, err := r.Store.ReadVersion(ctx, vs[0].ID)
		if err != nil {
			return res, fmt.Errorf("seal rotation: read version %s: %w", vs[0].ID, err)
		}
		old, err := ParseSealRing(text)
		if err != nil {
			return res, fmt.Errorf("seal rotation: the newest version: %w", err)
		}
		ring, err := old.Rotate(r.Rand)
		if err != nil {
			return res, fmt.Errorf("seal rotation: new key: %w", err)
		}
		// The list again just before the add: when another janitor run
		// added a version, that run did the rotation of this period.
		again, err := r.versions(ctx)
		if err != nil {
			return res, err
		}
		if len(again) > 0 && again[0].ID != vs[0].ID {
			vs = again
			res.Age = now().Sub(vs[0].Created)
		} else {
			if err := r.Store.Add(ctx, ring.String()); err != nil {
				return res, fmt.Errorf("seal rotation: add: %w", err)
			}
			rotated = true
			res.Rotated, res.Age = true, 0
			res.KeyIDs = ring.IDs()
			if r.Keys != nil {
				r.Keys.Set(ring)
			}
			// The list again: the cleanup must count the new version.
			if vs, err = r.versions(ctx); err != nil {
				return res, err
			}
		}
	}
	if !rotated && r.Keys != nil {
		if ring, err := r.Keys.Ring(ctx); err == nil {
			res.KeyIDs = ring.IDs()
		}
	}
	var errs []error
	for i, v := range vs {
		if i < 2 || v.ID == r.Keep {
			continue
		}
		if err := r.Store.Destroy(ctx, v.ID); err != nil {
			errs = append(errs, fmt.Errorf("seal rotation: destroy version %s: %w", v.ID, err))
			continue
		}
		res.Destroyed = append(res.Destroyed, v.ID)
	}
	return res, errors.Join(errs...)
}

// versions lists the versions, the newest first.
func (r *SealRotation) versions(ctx context.Context) ([]SealKeyVersion, error) {
	vs, err := r.Store.Versions(ctx)
	if err != nil {
		return nil, fmt.Errorf("seal rotation: list: %w", err)
	}
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].Created.After(vs[j].Created) })
	return vs, nil
}
