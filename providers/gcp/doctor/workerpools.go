// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.worker-pools (docs/worker-pools.md). It reads the
// worker pool state of the controller from the state bucket, with the
// same keys and the same code as the controller (workerpoolwire.ReadStatus).
// The result has pool names and numbers only: no token and no hash.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/workerpoolwire"
	"github.com/jobvm/cli/provider"
)

// apiState is a read-only provider.StateStore on the state objects of the
// controller (gs://JOBVM_STATE_BUCKET/state/KEY.json), through the API of
// the doctor. It has the format of providers/gcp.GCSState.
type apiState struct {
	API    API
	Bucket string
	Prefix string // "state/"
}

var _ provider.StateStore = apiState{}

// Get implements provider.StateStore. A missing object gives nil.
func (s apiState) Get(ctx context.Context, key string) ([]byte, string, error) {
	var raw json.RawMessage
	u := storageAPI + "b/" + url.PathEscape(s.Bucket) + "/o/" + url.PathEscape(s.Prefix+key+".json") + "?alt=media"
	if err := s.API.Get(ctx, u, &raw); err != nil {
		if IsNotFound(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	return raw, "", nil
}

// ListKeys implements provider.StateLister.
func (s apiState) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	return listStateKeys(ctx, s.API, storageAPI, s.Bucket, s.Prefix, prefix)
}

// listStateKeys lists the state keys that start with prefix. root is the
// root of the Cloud Storage JSON API, and dir is the folder of the state
// ("state/"). The caller needs storage.objects.list.
func listStateKeys(ctx context.Context, api API, root, bucket, dir, prefix string) ([]string, error) {
	q := url.Values{"prefix": {dir + prefix}, "fields": {"items/name,nextPageToken"}, "maxResults": {"1000"}}
	var keys []string
	err := pages.Each(100, func(tok string) (string, error) {
		if tok != "" {
			q.Set("pageToken", tok)
		}
		var page struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		if err := api.Get(ctx, root+"b/"+url.PathEscape(bucket)+"/o?"+q.Encode(), &page); err != nil {
			return "", err
		}
		for _, it := range page.Items {
			if k, ok := strings.CutSuffix(it.Name, ".json"); ok {
				keys = append(keys, strings.TrimPrefix(k, dir))
			}
		}
		return page.Next, nil
	})
	if err != nil {
		return nil, fmt.Errorf("the state keys of the bucket: %w", err)
	}
	return keys, nil
}

// Put implements provider.StateStore. The doctor never writes.
func (apiState) Put(context.Context, string, []byte, string) error {
	return errors.New("doctor: the state store is read-only")
}

func (c *Checker) workerPools(ctx context.Context) provider.Result {
	text := c.F.Get("JOBVM_WORKER_POOLS", "")
	cfg, err := workerpoolwire.Parse(text)
	if err != nil {
		// The parse errors name pools and fields, never a hash value.
		return fail("fix worker_pools in Terraform and apply", "JOBVM_WORKER_POOLS: %v", err)
	}
	if len(cfg.Pools) == 0 {
		return skip("no worker pool is configured")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: the worker pool state is in the memory of each controller instance, and only one replica works")
	}
	now := c.now()
	st, err := workerpoolwire.ReadStatus(ctx, apiState{API: c.API, Bucket: bucket, Prefix: "state/"}, envName(c.F.Env["JOBVM_ENV"]), cfg, now)
	if err != nil {
		return c.stateErr("worker pool state", err)
	}
	var down []string
	var details []string
	for _, s := range st {
		hb := "no heartbeat"
		if !s.LastHeartbeat.IsZero() {
			hb = "last heartbeat " + now.Sub(s.LastHeartbeat).Round(time.Second).String() + " ago"
		}
		details = append(details, fmt.Sprintf("%s: %s, %d of %d workers healthy, %d free slots, offers: %d open, %d claimed, %d started",
			s.Pool, hb, s.HealthyWorkers, s.Workers, s.FreeSlots, s.OpenOffers, s.ClaimedOffers, s.StartedOffers))
		if s.HealthyWorkers == 0 {
			down = append(down, s.Pool)
		}
	}
	var r provider.Result
	if len(down) > 0 {
		r = warn(docsurl.Links("start jobvm-worker on the hosts of the pool; check its pool name, token and controller_url (docs/worker-pools.md)"),
			"%d of %d pools have no healthy worker: %s; the placement skips them", len(down), len(st), strings.Join(down, ", "))
	} else {
		r = pass("%d pools, each has a healthy worker", len(st))
	}
	r.Details = details
	return r
}
