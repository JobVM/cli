// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

// Tests of the fixes of the security review of 2026-11-23 (H1 is in
// license_test.go, TestDefaultVerifierRefusesDevKey).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// TestFirstInstallGrace: a new install (state none) only warns for
// GracePeriod after its first start. A clock that goes back does not
// make the grace longer. The controller writes FirstStart once.
func TestFirstInstallGrace(t *testing.T) {
	v := testVerifier()
	st := Stored{InstallID: install, FirstStart: t0}
	if s := Evaluate(st, v, t0.Add(GracePeriod-time.Minute), ""); s.State != StateNone || s.Degraded || !s.Grace ||
		!strings.Contains(s.Summary(), "first-install grace") {
		t.Fatalf("in the grace: %+v %s", s, s.Summary())
	}
	if s := Evaluate(st, v, t0.Add(GracePeriod), ""); !s.Degraded || s.Grace {
		t.Fatalf("after the grace: %+v", s)
	}
	st.NewestSeen = t0.Add(GracePeriod + time.Hour)
	if s := Evaluate(st, v, t0, ""); !s.Degraded {
		t.Fatalf("a clock rollback extends the grace: %+v", s)
	}
	// No FirstStart (the doctor reads a state that no controller wrote): no grace.
	if s := Evaluate(Stored{InstallID: install}, v, t0, ""); !s.Degraded {
		t.Fatalf("no first start: %+v", s)
	}
	e := newTestEnv(t, nil)
	e.m.Client = nil
	ctx := context.Background()
	e.m.Tick(ctx)
	first := e.stored(t).FirstStart
	if !first.Equal(t0) {
		t.Fatalf("first start %v", first)
	}
	if r := DoctorResult(e.m.Status(), true, "license_id"); r.Status != provider.Warn {
		t.Fatalf("doctor in the grace: %+v", r)
	}
	e.now = t0.Add(20 * 24 * time.Hour)
	e.m.Tick(ctx)
	if got := e.stored(t).FirstStart; !got.Equal(first) {
		t.Fatalf("first start moved to %v", got)
	}
	if s := e.m.Status(); !s.Degraded || s.State != StateNone {
		t.Fatalf("after 20 days: %+v", s)
	}
}

// failStore is a state store that cannot be read.
type failStore struct{ provider.MemState }

func (f *failStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("store down")
}

// TestBadStateDegrades (M2): a stored state that does not decode is
// expired (degraded mode) at once. The controller does not overwrite it
// and does not make a new install (no new grace). A store that cannot be
// read fails open only for FailOpenFor.
func TestBadStateDegrades(t *testing.T) {
	e := newTestEnv(t, nil)
	e.m.Client = nil
	ctx := context.Background()
	if err := e.store.Put(ctx, StateKey(""), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	e.m.Tick(ctx)
	s := e.m.Status()
	if s.State != StateExpired || !s.Degraded || !s.BadState {
		t.Fatalf("bad state: %+v", s)
	}
	if v := e.m.ForJob(ctx, 1); !v.Degraded || v.Reason != ReasonExpired {
		t.Fatalf("job view %+v", v)
	}
	if b, _, _ := e.store.Get(ctx, StateKey("")); string(b) != "{" {
		t.Fatalf("the bad state was overwritten: %q", b)
	}
	if got := e.reasons(); len(got) == 0 || got[len(got)-1] != ReasonExpired {
		t.Fatalf("events %v", got)
	}
	if !strings.Contains(e.logs.String(), "does not decode") {
		t.Fatalf("no log line: %s", e.logs.String())
	}
	// The doctor and the CLI see the same state, with no error.
	rs, err := Read(ctx, e.store, "", testVerifier(), t0, "")
	if err != nil || !rs.BadState || !rs.Degraded {
		t.Fatalf("read: %+v %v", rs, err)
	}
	if r := DoctorResult(rs, true, "license_id"); r.Status != provider.Warn || !strings.Contains(r.Fix, "not valid JSON") {
		t.Fatalf("doctor: %+v", r)
	}

	f := newTestEnv(t, nil)
	f.m.Client = nil
	f.m.Store = &failStore{}
	f.m.Tick(ctx)
	if s := f.m.Status(); s.State != "" || f.m.ForJob(ctx, 1).Degraded {
		t.Fatalf("fail open at the start: %+v", s)
	}
	f.now = t0.Add(FailOpenFor)
	f.m.Tick(ctx)
	if s := f.m.Status(); s.State != StateExpired || !f.m.ForJob(ctx, 1).Degraded {
		t.Fatalf("after %s: %+v", FailOpenFor, s)
	}
}

// TestProjectHash (M4): a lease with project_hash is valid only in its
// project. A copy in another project is expired, and Accept refuses it.
// A lease without project_hash (an older lease) stays valid.
func TestProjectHash(t *testing.T) {
	v := testVerifier()
	l := lease(1, "", t0, 30)
	l.ProjectHash = Hash(l.LicenseID, "proj-a")
	tok := sign(t, devKey(), l)
	st := Stored{InstallID: install, Token: tok}
	if s := Evaluate(st, v, t0.Add(time.Hour), "proj-a"); s.State != StateValid {
		t.Fatalf("own project: %+v", s)
	}
	if s := Evaluate(st, v, t0.Add(time.Hour), "proj-b"); s.State != StateExpired || !strings.Contains(s.Why, "project_hash") {
		t.Fatalf("other project: %+v", s)
	}
	if _, _, err := Accept(Stored{InstallID: install}, v, tok, t0, Chain, "proj-b"); !errors.Is(err, ErrProject) {
		t.Fatalf("accept in another project: %v", err)
	}
	if _, _, err := Accept(Stored{InstallID: install}, v, tok, t0, Chain, "proj-a"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	// Home lab: the install ID is the project value.
	h := lease(2, "", t0, 30)
	h.ProjectHash = Hash(h.LicenseID, install)
	if s := Evaluate(Stored{InstallID: install, Token: sign(t, devKey(), h)}, v, t0, ""); s.State != StateValid {
		t.Fatalf("home lab: %+v", s)
	}
	if s := Evaluate(Stored{InstallID: install, Token: sign(t, devKey(), lease(3, "", t0, 30))}, v, t0, "proj-z"); s.State != StateValid {
		t.Fatalf("no project_hash: %+v", s)
	}
	b := lease(4, "", t0, 30)
	b.ProjectHash = "XYZ"
	if _, err := v.Verify(sign(t, devKey(), b)); !errors.Is(err, ErrPayload) {
		t.Fatalf("bad project_hash: %v", err)
	}
}

// TestRefreshAcceptsOwnProject: the refresh accepts a lease with the
// project_hash of its request.
func TestRefreshAcceptsOwnProject(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		l := lease(1, r.LeaseID, e.now, 30)
		l.InstallID = r.InstallID
		l.LicenseID = r.LicenseID
		l.ProjectHash = r.ProjectHash
		return 200, `{"lease":"` + sign(t, devKey(), l) + `"}`
	})
	e.m.Tick(context.Background())
	if s := e.m.Status(); s.State != StateValid || s.Lease.ProjectHash != Hash("lic-1", "my-project") {
		t.Fatalf("state %+v", s)
	}
}

// TestLicenseIDNotShown (M3): the summary and the logs hold a masked
// license ID or a short hash, never the full ID.
func TestLicenseIDNotShown(t *testing.T) {
	const full = "lic_0123456789abcdef01234567"
	l := lease(1, "", t0, 30)
	l.LicenseID = full
	s := Evaluate(Stored{InstallID: install, Token: sign(t, devKey(), l)}, testVerifier(), t0, "")
	if sum := s.Summary(); strings.Contains(sum, full) || !strings.Contains(sum, "lic_...4567") {
		t.Fatalf("summary %q", sum)
	}
	if h := IDHash(full); len(h) != 12 || strings.Contains(full, h) || IDHash(full+"x") == h {
		t.Fatalf("hash %q", h)
	}
	if MaskID("") != "-" || MaskID("short") != "..." {
		t.Fatal("mask of a short ID")
	}
}

// TestCheckURL (M3): the refresh sends the license ID only over https,
// or over http to a loopback host (tests).
func TestCheckURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://license.jobvm.dev/v1/lease": true,
		"http://localhost:8787/v1/lease":     true,
		"http://127.0.0.1:1234/v1/lease":     true,
		"http://[::1]:1234/v1/lease":         true,
		"http://license.jobvm.dev/v1/lease":  false,
		"http://10.0.0.1/v1/lease":           false,
		"ftp://license.jobvm.dev":            false,
		"license.jobvm.dev":                  false,
	} {
		if err := CheckURL(u); (err == nil) != ok {
			t.Errorf("%s: %v", u, err)
		}
	}
	if _, code, err := (Client{URL: "http://license.example/v1/lease"}).Refresh(context.Background(), Request{}); err == nil || code != CodeBadReply {
		t.Fatalf("http refresh: %s %v", code, err)
	}
}

// TestLeaseDurationLimit (review 2026-12-06): a signed lease that lasts
// more than MaxLeaseDuration does not verify. The longest air-gapped
// lease (400 days) verifies.
func TestLeaseDurationLimit(t *testing.T) {
	v := testVerifier()
	if _, err := v.Verify(sign(t, devKey(), lease(1, "", t0, MaxLeaseDays))); err != nil {
		t.Fatalf("400 days: %v", err)
	}
	l := lease(1, "", t0, 0)
	l.ExpiresAt = t0.Add(MaxLeaseDuration)
	if _, err := v.Verify(sign(t, devKey(), l)); err != nil {
		t.Fatalf("400 days and the margin: %v", err)
	}
	l.ExpiresAt = t0.Add(MaxLeaseDuration + time.Second)
	if _, err := v.Verify(sign(t, devKey(), l)); !errors.Is(err, ErrPayload) {
		t.Fatalf("too long: %v", err)
	}
	// Accept and Evaluate use the same check.
	tok := sign(t, devKey(), lease(1, "", t0, 10*365))
	if got, _, err := Accept(Stored{InstallID: install}, v, tok, t0, ChainOrNew, ""); !errors.Is(err, ErrPayload) || got.Token != "" {
		t.Fatalf("accept of a 10-year lease: %v", err)
	}
	if s := Evaluate(Stored{InstallID: install, Token: tok}, v, t0.Add(time.Hour), ""); s.State != StateExpired {
		t.Fatalf("evaluate of a 10-year lease: %+v", s)
	}
}

// TestLeaseFromFuture (review 2026-12-06): Accept refuses a lease whose
// issued_at is more than MaxIssuedAhead after now (or NewestSeen). The
// refused lease does not move NewestSeen.
func TestLeaseFromFuture(t *testing.T) {
	v := testVerifier()
	st := Stored{InstallID: install, NewestSeen: t0}
	far := t0.Add(30 * 24 * time.Hour)
	got, _, err := Accept(st, v, sign(t, devKey(), lease(1, "", far, 30)), t0, ChainOrNew, "")
	if !errors.Is(err, ErrFuture) {
		t.Fatalf("future lease: %v", err)
	}
	if !got.NewestSeen.Equal(t0) || got.Token != "" {
		t.Fatalf("a refused lease changed the state: %+v", got)
	}
	// A small clock difference is accepted.
	near := t0.Add(MaxIssuedAhead - time.Second)
	got, _, err = Accept(st, v, sign(t, devKey(), lease(1, "", near, 30)), t0, ChainOrNew, "")
	if err != nil || !got.NewestSeen.Equal(near) {
		t.Fatalf("near lease: %v %v", err, got.NewestSeen)
	}
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(1, "", t0.Add(MaxIssuedAhead+time.Second), 30)), t0, ChainOrNew, ""); !errors.Is(err, ErrFuture) {
		t.Fatalf("just over the limit: %v", err)
	}
	// NewestSeen ahead of the clock is the reference time.
	st.NewestSeen = t0.Add(time.Hour)
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(1, "", t0.Add(time.Hour+time.Minute), 30)), t0, ChainOrNew, ""); err != nil {
		t.Fatalf("lease near NewestSeen: %v", err)
	}
}
