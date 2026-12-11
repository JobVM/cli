// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

// The count with one claim key for each job (a store with item keys,
// provider.ItemState: GCS). The scalability study 2026-11 ("Several
// controller instances") measured the shard count with 3 instances: 2.02
// answers HTTP 429 for each job, and 792 of 2,000 jobs were not counted.
// Three instances shared the write limit of each of the 32 shard
// objects. Now no object has two writers in a burst:
//
//  1. A create-only write of the claim key of the job (GCS
//     ifGenerationMatch=0) claims the job. Only one caller wins, also
//     across instances. The claim holds a token and the lane key of the
//     instance: {"c": token, "l": lane key}.
//  2. The instance adds the job to its own lane key (statelane), with
//     the group commit of the shards (at most one write a second).
//  3. A done mark replaces the claim, 1 s after the claim (the write
//     limit of one object): {"d": unix seconds}. The caller does not
//     wait for it.
//
// A claim younger than claimLease gives Duplicate: the count of the
// claim runs now. An older open claim belongs to a count that stopped
// (a crash, or a write error). The next count then looks for the job
// key in the lane key of the claim. When it is there, the job counted:
// Duplicate. Else the next count takes the claim and counts the job.
//
// The shards of the old layout stay. A read sums them, and a new claim
// looks for the job key in its old shard first: a job that counted
// before the update does not count again. During a rolling update, an
// old instance does not see the claims: a job with one count on an old
// and one on a new instance can count twice (not measured).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"time"

	"github.com/jobvm/cli/provider"
)

// ClaimKeysPrefix is the key prefix of the claims. The claims are not
// item keys (provider.ItemKeysPrefix): the bucket deletes those after 3
// days, but a job on a self-hosted runner can run for 5 days, and its
// cleanup counts it a second time (a duplicate). The bucket deletes the
// claims 40 days after their last write (Terraform main.tf).
const ClaimKeysPrefix = "claims/"

// claimLease is how long an open claim blocks other counts of the job.
// A count writes its lane key within about 2 x DefaultTimeout after the
// claim (the write of the queue before it, then its own write).
var claimLease = time.Minute

// markRetry is how long the done mark tries again after errors. An open
// claim with no done mark still gives the right result while the lane
// key has the job key (RecentPerLane).
var markRetry = 10 * time.Minute

// claimItem is the value of the claim key of one job.
type claimItem struct {
	Claim int64  `json:"c,omitempty"` // the claim token (claimToken)
	Lane  string `json:"l,omitempty"` // the lane key of the claim
	Done  int64  `json:"d,omitempty"` // the done mark (Unix seconds)
}

func claimToken(now time.Time) int64 { return now.Unix()<<20 | (1 + rand.Int64N(1<<20-1)) }

func claimTime(token int64) time.Time { return time.Unix(token>>20, 0) }

var safeJobKey = regexp.MustCompile(`^[a-z0-9-]{1,100}$`)

// ItemKey returns the claim key of a job in a month.
func (c *Counter) ItemKey(month, jobKey string) string {
	if !safeJobKey.MatchString(jobKey) {
		// A runner name can have other characters: a hash is one key
		// for each name.
		h := sha256.Sum256([]byte(jobKey))
		jobKey = "h" + hex.EncodeToString(h[:16])
	}
	return ClaimKeysPrefix + c.prefix() + "/" + month + "/" + jobKey
}

// errNoChange tells mark that the claim is not its own: no write.
var errNoChange = errors.New("usage: no change")

// countItem counts a job with a claim key (see the top of this file).
func (c *Counter) countItem(ctx context.Context, month, jobKey, kind string) (string, error) {
	// The lane before the claim: a claim with no lane cannot count.
	lane, err := c.lanes().Join(ctx, month)
	if err != nil {
		return Failed, err
	}
	key := c.ItemKey(month, jobKey)
	var token int64
	var wrote time.Time
	for try := 0; ; try++ {
		if try >= 4 {
			return Failed, fmt.Errorf("usage: claim %s: %w", key, provider.ErrStateConflict)
		}
		b, ver, err := c.Store.Get(ctx, key)
		if err != nil {
			return Failed, err
		}
		if b == nil {
			// No claim. A job that counted in the old shard layout has
			// no claim either.
			old, _, err := c.Store.Get(ctx, c.ShardKey(month, shardOf(jobKey)))
			if err != nil {
				return Failed, err
			}
			if slices.Contains(decodeShard(old).Recent, jobKey) {
				return Duplicate, nil
			}
		} else {
			var it claimItem
			_ = json.Unmarshal(b, &it) // a bad value: take the claim
			now := time.Now()
			switch {
			case it.Done > 0:
				return Duplicate, nil
			case it.Claim != 0 && now.Sub(claimTime(it.Claim)) <= claimLease:
				return Duplicate, nil // the count of this claim runs now
			case it.Claim != 0 && it.Lane != "":
				// A count that stopped. Did it write its lane?
				lb, _, err := c.Store.Get(ctx, it.Lane)
				if err != nil {
					return Failed, err
				}
				if slices.Contains(decodeShard(lb).Recent, jobKey) {
					c.mark(ctx, key, it.Claim, now)
					return Duplicate, nil
				}
			}
		}
		token = claimToken(time.Now())
		v, _ := json.Marshal(claimItem{Claim: token, Lane: lane})
		wrote = time.Now()
		err = safePut(ctx, c.Store, key, v, ver)
		if errors.Is(err, provider.ErrStateConflict) {
			continue // another count wrote the key first: read it again
		}
		if err != nil {
			// The claim may be in the store (a lost answer). A count
			// after claimLease finds it, and the lane tells.
			return Failed, err
		}
		break
	}
	dup, err := c.add(ctx, lane, month, jobKey, kind, RecentPerLane)
	if err != nil {
		// The claim stays open: a count after claimLease looks in the
		// lane (the write can be in the store).
		return Failed, err
	}
	c.mark(ctx, key, token, wrote)
	if dup {
		return Duplicate, nil
	}
	return Counted, nil
}

// safePut is StateStore.Put. A panic of the store becomes an error.
func safePut(ctx context.Context, st provider.StateStore, key string, v []byte, ver string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("usage: state store panic: %v", r)
		}
	}()
	return st.Put(ctx, key, v, ver)
}

// mark writes the done mark of the claim token in key, in its own
// goroutine, CountWriteGap after wrote (the last write of the key). It
// changes only an open claim of token.
func (c *Counter) mark(ctx context.Context, key string, token int64, wrote time.Time) {
	c.marks.Add(1)
	go func() {
		defer c.marks.Done()
		ctx := context.WithoutCancel(ctx)
		if d := time.Until(wrote.Add(CountWriteGap)); d > 0 {
			time.Sleep(d)
		}
		end := time.Now().Add(markRetry)
		wait := 500 * time.Millisecond
		for {
			wctx, cancel := context.WithTimeout(ctx, c.timeout())
			err := safeUpdate(wctx, c.Store, key, func(b []byte) ([]byte, error) {
				var it claimItem
				if json.Unmarshal(b, &it) != nil || it.Claim != token {
					return nil, errNoChange // another count took the claim
				}
				return json.Marshal(claimItem{Done: time.Now().Unix()})
			})
			cancel()
			if errors.Is(err, errNoChange) {
				err = nil
			}
			if err == nil || time.Now().Add(wait).After(end) {
				return
			}
			time.Sleep(wait + rand.N(wait))
			wait = min(2*wait, 30*time.Second)
		}
	}()
}

// WaitMarks waits for the done marks that run now (tests and the bench).
func (c *Counter) WaitMarks() { c.marks.Wait() }
