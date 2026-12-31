// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package control

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jobvm/cli/provider"
)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]string{"active": Active, " Draining ": Draining, "PAUSED": Paused} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseMode("stopped"); err == nil || !strings.Contains(err.Error(), "active, draining, paused") {
		t.Errorf("bad mode: %v", err)
	}
}

func TestStateRules(t *testing.T) {
	for _, c := range []struct {
		mode                       string
		effective                  string
		newWork, hand, empty, warm bool
	}{
		{"", Active, false, false, false, false},
		{"bogus", Active, false, false, false, false},
		{Active, Active, false, false, false, false},
		{Draining, Draining, true, false, false, false},
		{Paused, Paused, true, true, true, true},
	} {
		s := State{Change: Change{Mode: c.mode}}
		if s.Effective() != c.effective || s.HoldsNewWork() != c.newWork || s.HoldsHandOut() != c.hand || s.EmptiesPools() != c.empty ||
			s.HoldsImageWarm() != c.warm {
			t.Errorf("%q: %s %v %v %v %v", c.mode, s.Effective(), s.HoldsNewWork(), s.HoldsHandOut(), s.EmptiesPools(), s.HoldsImageWarm())
		}
	}
}

func TestSetGetHistory(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	s := &Store{State: st, Env: "Prod Env", TTL: -1}
	if s.Key() != "control/prod-env/mode" {
		t.Errorf("key %s", s.Key())
	}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	got, err := s.Get(ctx, now)
	if err != nil || got.Effective() != Active || got.Seq != 0 {
		t.Fatalf("no object: %+v %v", got, err)
	}
	if _, _, err := s.Set(ctx, Draining, " ", "ops", now); err == nil {
		t.Error("no reason must fail")
	}
	if _, _, err := s.Set(ctx, Active, "x", "ops", now); !errors.Is(err, ErrSameMode) {
		t.Errorf("active again: %v", err)
	}
	before, after, err := s.Set(ctx, Draining, "image upgrade", "ops", now)
	if err != nil || before.Effective() != Active || after.Mode != Draining || after.Previous != Active || after.Seq != 1 ||
		after.By != "ops" || after.Reason != "image upgrade" || !after.At.Equal(now) {
		t.Fatalf("set: %+v %+v %v", before, after, err)
	}
	_, after, err = s.Set(ctx, Paused, strings.Repeat("ab, ", 100), "ops2", now.Add(time.Minute))
	if err != nil || after.Previous != Draining || len(after.Reason) > MaxReason || len(after.Reason) < MaxReason-4 || len(after.History) != 1 || after.History[0].Mode != Draining {
		t.Fatalf("second set: %+v %v", after, err)
	}
	got, _ = s.Get(ctx, now)
	if got.Effective() != Paused || got.Seq != 2 {
		t.Fatalf("get: %+v", got)
	}
	for i := range 30 {
		mode := Active
		if i%2 == 0 {
			mode = Draining
		}
		if _, _, err := s.Set(ctx, mode, "flip", "ops", now); err != nil {
			t.Fatal(err)
		}
	}
	got, _ = s.Get(ctx, now)
	if len(got.History) != maxHistory {
		t.Errorf("history %d, want %d", len(got.History), maxHistory)
	}
}

// failState fails each read while fail is true.
type failState struct {
	provider.MemState
	fail  bool
	reads int
}

func (f *failState) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.reads++
	if f.fail {
		return nil, "", errors.New("store down")
	}
	return f.MemState.Get(ctx, key)
}

// The cross-instance read: instance B sees the change of instance A
// (or of the CLI) after its cache TTL, not before. A read error keeps
// the last mode that B read.
func TestCacheTTLAcrossInstances(t *testing.T) {
	ctx := context.Background()
	st := &failState{}
	a := &Store{State: st, TTL: -1}
	b := &Store{State: st} // DefaultCacheTTL
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if got, _ := b.Get(ctx, now); got.Effective() != Active {
		t.Fatal(got)
	}
	if _, _, err := a.Set(ctx, Paused, "incident", "ops", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, now.Add(DefaultCacheTTL-time.Second)); got.Effective() != Active {
		t.Fatalf("B read the store before its TTL: %s", got.Effective())
	}
	if got, _ := b.Get(ctx, now.Add(DefaultCacheTTL)); got.Effective() != Paused {
		t.Fatalf("B after its TTL: %s", got.Effective())
	}
	st.fail = true
	t1 := now.Add(3 * DefaultCacheTTL)
	got, err := b.Get(ctx, t1)
	if err == nil || got.Effective() != Paused {
		t.Fatalf("read error: %s %v (want the last mode and the error)", got.Effective(), err)
	}
	// The negative cache: no read until the TTL ends, and ErrStale with
	// the last mode, not a good read.
	st.reads = 0
	if got, err := b.Get(ctx, t1.Add(DefaultCacheTTL-time.Second)); !errors.Is(err, ErrStale) || got.Effective() != Paused || st.reads != 0 {
		t.Fatalf("in the TTL after an error: %s %v, reads %d", got.Effective(), err, st.reads)
	}
	if _, err := b.Get(ctx, t1.Add(DefaultCacheTTL)); err == nil || errors.Is(err, ErrStale) || st.reads != 1 {
		t.Fatalf("after the TTL: %v, reads %d", err, st.reads)
	}
	// A good read ends the stale state.
	st.fail = false
	if _, err := b.Get(ctx, t1.Add(2*DefaultCacheTTL)); err != nil {
		t.Fatalf("good read: %v", err)
	}
	if _, err := b.Get(ctx, t1.Add(2*DefaultCacheTTL+time.Second)); err != nil {
		t.Fatalf("cache after a good read: %v", err)
	}
}

// A new instance with no good read gets active (fail open) and an
// error, also from the cache in the TTL: a caller that must be sure of
// the mode does not take it as a good read.
func TestFirstReadErrorFailOpenNotSure(t *testing.T) {
	ctx := context.Background()
	st := &failState{fail: true}
	b := &Store{State: st}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	got, err := b.Get(ctx, now)
	if err == nil || errors.Is(err, ErrStale) || got.Effective() != Active || got.HoldsNewWork() {
		t.Fatalf("first read error: %+v %v", got, err)
	}
	for _, f := range []func() (State, error){
		func() (State, error) { return b.Get(ctx, now.Add(time.Second)) },
		func() (State, error) { return b.GetFresh(ctx, now.Add(time.Second)) },
		func() (State, error) { return b.GetAtLeast(ctx, now.Add(time.Second), 7) },
	} {
		if got, err := f(); !errors.Is(err, ErrStale) || got.Effective() != Active {
			t.Fatalf("in the TTL: %+v %v, want active and ErrStale", got, err)
		}
	}
	if st.reads != 1 {
		t.Errorf("%d reads, want 1", st.reads)
	}
}

// GetAtLeast reads the store again when the cache is older than the
// change, and keeps the negative cache after a read error.
// gateState blocks the first Get until release closes, and then fails it.
// The other Gets read the store.
type gateState struct {
	provider.MemState
	started chan struct{}
	release chan struct{}
	first   bool
}

func (g *gateState) Get(ctx context.Context, key string) ([]byte, string, error) {
	if g.first {
		g.first = false
		close(g.started)
		<-g.release
		return nil, "", errors.New("store down")
	}
	return g.MemState.Get(ctx, key)
}

// A read error that ends after a good read of another caller keeps the
// newer state of that read. The error and the failed mark are one
// change (run with -race).
func TestGetErrorAfterConcurrentGoodRead(t *testing.T) {
	ctx := context.Background()
	st := &gateState{started: make(chan struct{}), release: make(chan struct{})}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	cli := &Store{State: &st.MemState, TTL: -1}
	if _, _, err := cli.Set(ctx, Paused, "incident", "ops", now); err != nil {
		t.Fatal(err)
	}
	st.first = true
	s := &Store{State: st, TTL: -1}
	type res struct {
		st  State
		err error
	}
	done := make(chan res)
	go func() {
		got, err := s.Get(ctx, now)
		done <- res{got, err}
	}()
	<-st.started
	if got, err := s.Get(ctx, now); err != nil || got.Effective() != Paused {
		t.Fatalf("good read: %s %v", got.Effective(), err)
	}
	close(st.release)
	r := <-done
	if r.err == nil || r.st.Effective() != Paused {
		t.Fatalf("failed read: %s %v, want the newer paused and the error", r.st.Effective(), r.err)
	}
	// The cache keeps paused after the error, as a stale state.
	s.TTL = time.Minute
	if got, err := s.Get(ctx, now.Add(time.Second)); !errors.Is(err, ErrStale) || got.Effective() != Paused {
		t.Fatalf("after the error: %s %v", got.Effective(), err)
	}
}

func TestGetAtLeast(t *testing.T) {
	ctx := context.Background()
	st := &failState{}
	cli := &Store{State: st, TTL: -1}
	b := &Store{State: st} // DefaultCacheTTL
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, _, err := cli.Set(ctx, Paused, "incident", "ops", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, now); got.Effective() != Paused {
		t.Fatal(got.Effective())
	}
	_, after, err := cli.Set(ctx, Active, "done", "ops", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, now.Add(time.Second)); got.Effective() != Paused {
		t.Fatalf("Get in the TTL: %s, want the cached paused", got.Effective())
	}
	st.reads = 0
	if got, err := b.GetAtLeast(ctx, now.Add(time.Second), after.Seq); err != nil || got.Effective() != Active || st.reads != 1 {
		t.Fatalf("GetAtLeast: %s %v, reads %d", got.Effective(), err, st.reads)
	}
	// The cache has the change now: no read.
	if got, _ := b.GetAtLeast(ctx, now.Add(2*time.Second), after.Seq); got.Effective() != Active || st.reads != 1 {
		t.Fatalf("GetAtLeast again: %s, reads %d", got.Effective(), st.reads)
	}
	// A read error: the negative cache stays for the TTL.
	st.fail = true
	t1 := now.Add(time.Hour)
	if _, err := b.GetAtLeast(ctx, t1, after.Seq+1); err == nil || st.reads != 2 {
		t.Fatalf("read error: %v, reads %d", err, st.reads)
	}
	for range 5 {
		if got, err := b.GetAtLeast(ctx, t1.Add(time.Second), after.Seq+1); !errors.Is(err, ErrStale) || got.Effective() != Active {
			t.Fatalf("in the TTL after an error: %s %v, want active and ErrStale", got.Effective(), err)
		}
	}
	if st.reads != 2 {
		t.Fatalf("%d reads in the TTL after an error, want 2", st.reads)
	}
}

// GetFresh reads the store also in the TTL. After a read error, the
// negative cache stays for the TTL.
func TestGetFresh(t *testing.T) {
	ctx := context.Background()
	st := &failState{}
	cli := &Store{State: st, TTL: -1}
	b := &Store{State: st} // DefaultCacheTTL
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if _, _, err := cli.Set(ctx, Paused, "incident", "ops", now); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(ctx, now); got.Effective() != Paused {
		t.Fatal(got.Effective())
	}
	if _, _, err := cli.Set(ctx, Active, "done", "ops", now); err != nil {
		t.Fatal(err)
	}
	st.reads = 0
	if got, err := b.GetFresh(ctx, now.Add(time.Second)); err != nil || got.Effective() != Active || st.reads != 1 {
		t.Fatalf("GetFresh: %s %v, reads %d", got.Effective(), err, st.reads)
	}
	// Each call reads.
	if _, err := b.GetFresh(ctx, now.Add(2*time.Second)); err != nil || st.reads != 2 {
		t.Fatalf("GetFresh again: %v, reads %d", err, st.reads)
	}
	// A read error: the negative cache stays for the TTL.
	st.fail = true
	t1 := now.Add(time.Hour)
	if got, err := b.GetFresh(ctx, t1); err == nil || got.Effective() != Active || st.reads != 3 {
		t.Fatalf("read error: %s %v, reads %d", got.Effective(), err, st.reads)
	}
	for range 5 {
		if got, err := b.GetFresh(ctx, t1.Add(time.Second)); !errors.Is(err, ErrStale) || got.Effective() != Active {
			t.Fatalf("in the TTL after an error: %s %v, want active and ErrStale", got.Effective(), err)
		}
	}
	if st.reads != 3 {
		t.Fatalf("%d reads in the TTL after an error, want 3", st.reads)
	}
	// After the TTL, the next call reads again.
	st.fail = false
	if _, err := b.GetFresh(ctx, t1.Add(DefaultCacheTTL)); err != nil || st.reads != 4 {
		t.Fatalf("after the TTL: %v, reads %d", err, st.reads)
	}
}

// One announcement for each change, also with several instances.
func TestAnnounceOnce(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	a := &Store{State: st, TTL: -1}
	b := &Store{State: st, TTL: -1}
	now := time.Now()
	if _, won, err := a.Announce(ctx, State{}, now); won || err != nil {
		t.Fatal("no change: no announcement")
	}
	_, after, err := a.Set(ctx, Draining, "x", "ops", now)
	if err != nil {
		t.Fatal(err)
	}
	got1, won1, err1 := a.Announce(ctx, after, now)
	_, won2, err2 := b.Announce(ctx, after, now)
	if got1.Seq != 1 || got1.Announced != 1 {
		t.Errorf("announced state %+v", got1)
	}
	if err1 != nil || err2 != nil || !won1 || won2 {
		t.Fatalf("announce: %v %v %v %v", won1, won2, err1, err2)
	}
	got, _ := b.Get(ctx, now)
	if got.Announced != got.Seq {
		t.Errorf("state %+v", got)
	}
	// The next change is announced again.
	// The caller has an old state (Seq 1, not announced in its copy),
	// and two changes came: the announced state is the newest.
	old := after
	old.Announced = 0
	_, _, _ = a.Set(ctx, Active, "done", "ops", now)
	if got, won, _ := b.Announce(ctx, old, now); !won || got.Effective() != Active || got.Seq != 2 {
		t.Errorf("second change: won %v, state %+v", won, got)
	}
}

// CleanText removes a secret and the characters that hide text, also a secret
// that such a character splits.
func TestCleanTextSecrets(t *testing.T) {
	for in, want := range map[string]string{
		"key ghp_0123456789abcdefghijABCDEFGHIJ012345":            "key [REDACTED]",
		"key ghp_0123456789\u200babcdefghijABCDEFGHIJ012345 done": "key [REDACTED] done",
		"a\u202egnp.exe":                        "agnp.exe",
		"upgrade to 1.3.0, by dana@example.com": "upgrade to 1.3.0, by dana@example.com",
	} {
		if got := CleanText(in, MaxReason); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Set removes the control characters of the reason and the name, and
// cuts both on a character boundary.
func TestSetCleansText(t *testing.T) {
	ctx := context.Background()
	s := &Store{State: &provider.MemState{}, TTL: -1}
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	_, after, err := s.Set(ctx, Draining, "up\ngrade\x1b[2J\tnow\x7f\u0085\xff", "ev\x00e\r\nfake line", now)
	if err != nil {
		t.Fatal(err)
	}
	if after.Reason != "up grade [2J now" || after.By != "ev e  fake line" {
		t.Fatalf("reason %q, by %q", after.Reason, after.By)
	}
	for _, r := range after.Reason + after.By {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("control character %q", r)
		}
	}
	if _, _, err := s.Set(ctx, Paused, "\x1b\n\t", "ops", now); err == nil {
		t.Error("a reason of control characters only must fail")
	}
	_, after, err = s.Set(ctx, Paused, strings.Repeat("é", 200), strings.Repeat("dana ", MaxBy), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Reason) > MaxReason || !utf8.ValidString(after.Reason) || len(after.By) > MaxBy || len(after.By) < MaxBy-5 {
		t.Fatalf("cut: %d %v %d", len(after.Reason), utf8.ValidString(after.Reason), len(after.By))
	}
}

// A read of another request that ends during the write must not hide the change.
func TestRememberOwnChange(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	s := &Store{}
	s.remember(State{Seq: 1}, t0.Add(50*time.Millisecond)) // the old mode, read later
	s.remember(State{Seq: 2}, t0)                          // the change, with the time of its start
	if s.last.Seq != 2 {
		t.Fatalf("the change is lost: %+v", s.last)
	}
	s.remember(State{Seq: 1}, t0.Add(-time.Second)) // a slow read from before the change
	if s.last.Seq != 2 {
		t.Fatalf("an old read replaced the change: %+v", s.last)
	}
	s.remember(State{}, t0.Add(time.Minute)) // a new read: the state object was deleted
	if s.last.Seq != 0 {
		t.Fatalf("a deleted state stays: %+v", s.last)
	}
}
