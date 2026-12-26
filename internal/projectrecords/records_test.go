// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package projectrecords

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

var now0 = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

type fakeSource struct {
	mu      sync.Mutex
	queries []provider.RecordsQuery
	iam     int
	err     error
	iamErr  error
}

func (f *fakeSource) ProjectRecords(_ context.Context, q provider.RecordsQuery) (provider.RecordsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	if f.err != nil && !errors.Is(f.err, pages.ErrIncomplete) {
		return provider.RecordsResult{Calls: 1}, f.err
	}
	return provider.RecordsResult{Calls: 11, Series: 40,
		Gateways: []provider.NATGateway{{Region: "us-central1", Gateway: "jobvm", DroppedNoPorts: 12}},
		VMs:      []provider.VMRecord{{Name: "jobvm-101", NATDroppedNoPorts: 12, NATGateway: "jobvm"}}}, f.err
}

func (f *fakeSource) RoleRecommendations(_ context.Context, members []string) ([]provider.RoleRecommendation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.iam++
	if f.iamErr != nil && !errors.Is(f.iamErr, pages.ErrIncomplete) {
		return nil, f.iamErr
	}
	return []provider.RoleRecommendation{{ID: "r-1", Member: members[0], Subtype: "REMOVE_ROLE", RemovedRole: "roles/storage.admin"}}, f.iamErr
}

func newTracker(src provider.ProjectRecorder, st provider.StateStore, now *time.Time) (*Tracker, *[]Read) {
	var reads []Read
	tr := &Tracker{Source: src, Store: st, Prefix: "jobvm-", Gateways: []string{"jobvm"},
		Members: func() []string { return []string{"serviceAccount:jobvm-runner@p1.iam.gserviceaccount.com"} },
		Now:     func() time.Time { return *now },
		Emit:    func(_ context.Context, r Read) { reads = append(reads, r) }}
	return tr, &reads
}

func TestTickWindowsAndClaim(t *testing.T) {
	src := &fakeSource{}
	st := &provider.MemState{}
	now := now0
	tr, reads := newTracker(src, st, &now)
	if err := tr.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The first window: one interval, ending Delay before now.
	if len(src.queries) != 1 || src.iam != 1 || len(*reads) != 1 {
		t.Fatalf("queries %+v, iam %d, reads %d", src.queries, src.iam, len(*reads))
	}
	q := src.queries[0]
	if !q.End.Equal(now0.Add(-Delay)) || !q.Start.Equal(now0.Add(-Delay-DefaultInterval)) || q.Prefix != "jobvm-" || q.Gateways[0] != "jobvm" {
		t.Errorf("query %+v", q)
	}
	r := (*reads)[0]
	if !r.Metrics || r.Status != StatusOK || !r.IAM || r.IAMStatus != StatusOK || len(r.Recs) != 1 || len(r.Result.VMs) != 1 {
		t.Errorf("read %+v", r)
	}
	// Within the interval: no read. Another instance adopts the stored snapshot.
	now = now0.Add(30 * time.Minute)
	_ = tr.Tick(context.Background())
	src2 := &fakeSource{}
	tr2, reads2 := newTracker(src2, st, &now)
	_ = tr2.Tick(context.Background())
	if len(src.queries) != 1 || len(src2.queries) != 0 || len(*reads2) != 0 || tr2.Snapshot().Series != 40 {
		t.Errorf("fresh: queries %d %d, snapshot %+v", len(src.queries), len(src2.queries), tr2.Snapshot())
	}
	// After the interval: the next window starts at the end of the last one.
	// The recommendations are not due (once a day).
	now = now0.Add(61 * time.Minute)
	if err := tr2.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(src2.queries) != 1 || src2.iam != 0 {
		t.Fatalf("second read: queries %d, iam %d", len(src2.queries), src2.iam)
	}
	if q2 := src2.queries[0]; !q2.Start.Equal(q.End) || !q2.End.Equal(now.Add(-Delay).Truncate(time.Minute)) {
		t.Errorf("second window %+v after %+v", q2, q)
	}
	if s := tr2.Snapshot(); s.SeriesDay != 80 || s.IAMRecs != 1 {
		t.Errorf("snapshot %+v", s)
	}
	// A claim of another instance blocks a read.
	now = now0.Add(3 * time.Hour)
	_ = provider.UpdateState(context.Background(), st, StateKey, func(old []byte) ([]byte, error) {
		return []byte(fmt.Sprintf(`{"updated":%q,"claimed":%q}`, now0.Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339))), nil
	})
	src3 := &fakeSource{}
	tr3, _ := newTracker(src3, st, &now)
	_ = tr3.Tick(context.Background())
	if len(src3.queries) != 0 {
		t.Error("a claimed read ran")
	}
	// An old claim does not block. The window is at most MaxWindow.
	now = now0.Add(3*time.Hour + ClaimTTL + time.Minute)
	_ = tr3.Tick(context.Background())
	if len(src3.queries) != 1 {
		t.Fatal("an old claim blocked the read")
	}
	if q3 := src3.queries[0]; q3.End.Sub(q3.Start) != DefaultInterval {
		// No window end in the stored value: one interval.
		t.Errorf("window %v", q3.End.Sub(q3.Start))
	}
}

func TestMaxWindow(t *testing.T) {
	src := &fakeSource{}
	st := &provider.MemState{}
	_ = provider.UpdateState(context.Background(), st, StateKey, func([]byte) ([]byte, error) {
		return []byte(fmt.Sprintf(`{"updated":%q,"window_end":%q,"iam_updated":%q}`, now0.Add(-48*time.Hour).Format(time.RFC3339),
			now0.Add(-48*time.Hour).Format(time.RFC3339), now0.Format(time.RFC3339))), nil
	})
	now := now0
	tr, _ := newTracker(src, st, &now)
	_ = tr.Tick(context.Background())
	if len(src.queries) != 1 || src.queries[0].End.Sub(src.queries[0].Start) != MaxWindow || src.iam != 0 {
		t.Errorf("queries %+v, iam %d", src.queries, src.iam)
	}
}

func TestDenied(t *testing.T) {
	src := &fakeSource{err: fmt.Errorf("%w: HTTP 403", provider.ErrRecordsDenied),
		iamErr: fmt.Errorf("%w: SERVICE_DISABLED", provider.ErrRecordsDenied)}
	now := now0
	tr, reads := newTracker(src, &provider.MemState{}, &now)
	if err := tr.Tick(context.Background()); err == nil {
		t.Error("a denied read must give an error")
	}
	r := (*reads)[0]
	if r.Status != StatusDenied || r.IAMStatus != StatusDenied || r.Error == "" {
		t.Errorf("read %+v", r)
	}
	s := tr.Snapshot()
	if !s.WindowEnd.Equal(now0.Add(-Delay-DefaultInterval)) || s.Status != StatusDenied || s.IAMStatus != StatusDenied {
		t.Errorf("snapshot %+v", s)
	}
	// The recommendations are tried again after IAMRetryAfter.
	src.err, src.iamErr = nil, nil
	now = now0.Add(IAMRetryAfter - time.Minute)
	_ = tr.Tick(context.Background())
	if src.iam != 1 {
		t.Errorf("recommendations before IAMRetryAfter: %d", src.iam)
	}
	now = now0.Add(IAMRetryAfter + time.Minute)
	_ = tr.Tick(context.Background())
	if src.iam != 2 {
		t.Errorf("recommendations after IAMRetryAfter: %d", src.iam)
	}
	// The metric window after a failed read starts at the first window.
	if n := len(src.queries); n < 2 || src.queries[1].End.Sub(src.queries[1].Start) < 2*time.Hour {
		t.Errorf("queries %+v", src.queries)
	}
}

func TestNoMembers(t *testing.T) {
	src := &fakeSource{}
	now := now0
	tr, _ := newTracker(src, nil, &now)
	tr.Members = nil
	_ = tr.Tick(context.Background())
	if src.iam != 0 || len(src.queries) != 1 {
		t.Errorf("iam %d, queries %d", src.iam, len(src.queries))
	}
}

// A read that got only a part of the records: the known part goes to Emit,
// the status tells it, and the window moves on (a new read of the same
// window stops at the same place).
func TestIncomplete(t *testing.T) {
	src := &fakeSource{err: fmt.Errorf("%w: more than 20 pages", pages.ErrIncomplete), iamErr: fmt.Errorf("%w: more than 20 pages", pages.ErrIncomplete)}
	now := now0
	tr, reads := newTracker(src, &provider.MemState{}, &now)
	if err := tr.Tick(context.Background()); !errors.Is(err, pages.ErrIncomplete) {
		t.Errorf("error %v", err)
	}
	r := (*reads)[0]
	if r.Status != StatusIncomplete || r.IAMStatus != StatusIncomplete || r.Error == "" || r.IAMError == "" || len(r.Result.VMs) != 1 || len(r.Recs) != 1 {
		t.Errorf("read %+v", r)
	}
	s := tr.Snapshot()
	if !s.WindowEnd.Equal(now0.Add(-Delay)) || s.Status != StatusIncomplete || s.VMs != 1 || s.IAMStatus != StatusIncomplete {
		t.Errorf("snapshot %+v", s)
	}
	now = now0.Add(IAMRetryAfter + time.Minute)
	_ = tr.Tick(context.Background())
	if src.iam != 1 {
		t.Errorf("%d reads of the recommendations; want the next one after a day", src.iam)
	}
}
