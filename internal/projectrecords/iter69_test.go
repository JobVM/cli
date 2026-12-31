// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package projectrecords

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

type stubRecSource struct {
	iamErr error
	onIAM  func()
}

func (s stubRecSource) ProjectRecords(context.Context, provider.RecordsQuery) (provider.RecordsResult, error) {
	return provider.RecordsResult{}, nil
}

func (s stubRecSource) RoleRecommendations(context.Context, []string) ([]provider.RoleRecommendation, error) {
	if s.onIAM != nil {
		s.onIAM()
	}
	return nil, s.iamErr
}

func TestIter69IAMFailureKeepsActualTimeAndRetriesIn6h(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	st := &provider.MemState{}
	tr := &Tracker{
		Source:  stubRecSource{iamErr: errors.New("boom")},
		Store:   st,
		Prefix:  "jobvm-",
		Members: func() []string { return []string{"serviceAccount:r@p.iam.gserviceaccount.com"} },
		Now:     func() time.Time { return now },
	}
	_ = tr.Tick(context.Background())
	snap := tr.Snapshot()
	if !snap.IAMUpdated.Equal(now) {
		t.Fatalf("IAMUpdated = %v, want %v (not backdated)", snap.IAMUpdated, now)
	}
	if _, iam := tr.due(snap, now.Add(5*time.Hour)); iam {
		t.Fatal("expected IAM not due after 5h")
	}
	if _, iam := tr.due(snap, now.Add(IAMRetryAfter)); !iam {
		t.Fatal("expected IAM due after IAMRetryAfter")
	}
}

func TestIter69StaleClaimDoesNotOverwriteNewer(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(ClaimTTL + time.Minute)
	st := &provider.MemState{}
	tr := &Tracker{
		Store:   st,
		Prefix:  "jobvm-",
		Members: func() []string { return []string{"serviceAccount:r@p.iam.gserviceaccount.com"} },
		Source: stubRecSource{onIAM: func() {
			// Another instance steals the claim and writes a newer snapshot.
			_, etag, gerr := st.Get(context.Background(), StateKey)
			if gerr != nil {
				t.Errorf("Get: %v", gerr)
				return
			}
			newer, _ := json.Marshal(Snapshot{Updated: t1, Status: StatusOK, Claimed: t1})
			if perr := st.Put(context.Background(), StateKey, newer, etag); perr != nil {
				t.Errorf("Put: %v", perr)
			}
		}},
		Now: func() time.Time { return t0 },
	}
	if err := tr.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _, err := st.Get(context.Background(), StateKey)
	if err != nil {
		t.Fatal(err)
	}
	var got Snapshot
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Updated.Equal(t1) {
		t.Fatalf("stale claim overwrote newer snapshot: got Updated=%v, want %v", got.Updated, t1)
	}
}
