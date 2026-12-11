// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// fakeSealStore is a SealKeyStore in memory.
type fakeSealStore struct {
	now       func() time.Time
	versions  []SealKeyVersion
	values    map[string]string
	n         int
	destroyed []string
	failAdd   error
	failRead  error
	// beforeRead runs once before the next read: a test adds the
	// version of another janitor run there.
	beforeRead func()
}

func (f *fakeSealStore) add(value string, at time.Time) {
	f.n++
	id := strconv.Itoa(f.n)
	f.versions = append(f.versions, SealKeyVersion{ID: id, Created: at, Enabled: true})
	if f.values == nil {
		f.values = map[string]string{}
	}
	f.values[id] = value
}

func (f *fakeSealStore) Versions(context.Context) ([]SealKeyVersion, error) {
	return append([]SealKeyVersion(nil), f.versions...), nil
}

func (f *fakeSealStore) Read(ctx context.Context) (string, error) {
	if b := f.beforeRead; b != nil {
		f.beforeRead = nil
		b()
	}
	if f.failRead != nil {
		return "", f.failRead
	}
	return f.values[strconv.Itoa(f.n)], nil
}

func (f *fakeSealStore) ReadVersion(_ context.Context, id string) (string, error) {
	if b := f.beforeRead; b != nil {
		f.beforeRead = nil
		b()
	}
	if f.failRead != nil {
		return "", f.failRead
	}
	v, ok := f.values[id]
	if !ok {
		return "", errors.New("no version " + id)
	}
	return v, nil
}

func (f *fakeSealStore) Add(_ context.Context, v string) error {
	if f.failAdd != nil {
		return f.failAdd
	}
	f.add(v, f.now())
	return nil
}

func (f *fakeSealStore) Destroy(_ context.Context, id string) error {
	for i, v := range f.versions {
		if v.ID == id {
			f.versions = append(f.versions[:i], f.versions[i+1:]...)
			delete(f.values, id)
			f.destroyed = append(f.destroyed, id)
			return nil
		}
	}
	return errors.New("not found")
}

func TestSealRotationTick(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	st := &fakeSealStore{now: clock}
	tfRing := SealRing{randKey(t)}
	st.add(tfRing.String(), now) // version 1: Terraform
	keys := NewSealKeys(tfRing, nil)
	r := &SealRotation{Keys: keys, Store: st, Every: 24 * time.Hour, Keep: "1", Now: clock}
	ctx := context.Background()

	// Young: nothing.
	now = now.Add(23 * time.Hour)
	res, err := r.Tick(ctx)
	if err != nil || res.Rotated || len(res.Destroyed) > 0 {
		t.Fatalf("young: %+v %v", res, err)
	}
	// A tick a little before the full period rotates (the slack).
	now = now.Add(57 * time.Minute)
	res, err = r.Tick(ctx)
	if err != nil || !res.Rotated || st.n != 2 {
		t.Fatalf("rotate: %+v %v", res, err)
	}
	ring, _ := ParseSealRing(st.values["2"])
	if len(ring) != 2 || SealKeyID(ring.SealKey()) != SealKeyID(tfRing[0]) {
		t.Fatal("the first rotation must keep the Terraform key as the seal key")
	}
	// The holder of this instance has the new ring at once.
	if got, _ := keys.Ring(ctx); got.String() != ring.String() {
		t.Fatal("Tick did not set the ring of the holder")
	}
	if len(res.KeyIDs) != 2 || res.KeyIDs[0] != SealKeyID(ring[0]) {
		t.Fatalf("key IDs %v", res.KeyIDs)
	}
	// The next tick 10 min later: nothing.
	now = now.Add(10 * time.Minute)
	if res, _ = r.Tick(ctx); res.Rotated {
		t.Fatal("rotated twice in one period")
	}
	// More periods: the cleanup keeps the 2 newest and the Terraform
	// version.
	for i := 0; i < 4; i++ {
		now = now.Add(24 * time.Hour)
		if res, err = r.Tick(ctx); err != nil || !res.Rotated {
			t.Fatalf("period %d: %+v %v", i, res, err)
		}
	}
	var ids []string
	for _, v := range st.versions {
		ids = append(ids, v.ID)
	}
	if len(ids) != 3 || ids[0] != "1" || ids[1] != "5" || ids[2] != "6" {
		t.Fatalf("versions %v, want [1 5 6]", ids)
	}
	if len(st.destroyed) != 3 {
		t.Fatalf("destroyed %v", st.destroyed)
	}
	last, _ := ParseSealRing(st.values["6"])
	if len(last) != SealRingMax {
		t.Fatalf("ring has %d keys", len(last))
	}
	prev, _ := ParseSealRing(st.values["5"])
	if SealKeyID(last.SealKey()) != SealKeyID(prev[0]) {
		t.Fatal("the seal key is not the newest key of the version before")
	}
}

func TestSealRotationErrors(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ctx := context.Background()
	if _, err := (&SealRotation{Store: &fakeSealStore{now: clock}, Every: time.Minute}).Tick(ctx); err == nil {
		t.Fatal("a period of 1 min accepted")
	}
	if _, err := (&SealRotation{Store: &fakeSealStore{now: clock}, Every: 24 * time.Hour}).Tick(ctx); err == nil {
		t.Fatal("no version accepted")
	}
	st := &fakeSealStore{now: clock}
	st.add("not a key", now)
	r := &SealRotation{Store: st, Every: 24 * time.Hour, Now: clock}
	now = now.Add(25 * time.Hour)
	if _, err := r.Tick(ctx); err == nil || st.n != 1 {
		t.Fatal("a bad newest value must stop the rotation")
	}
	st = &fakeSealStore{now: clock}
	st.add(SealRing{randKey(t)}.String(), now.Add(-25*time.Hour))
	st.failAdd = errors.New("denied")
	keys := NewSealKeys(nil, nil)
	r = &SealRotation{Keys: keys, Store: st, Every: 24 * time.Hour, Now: clock}
	if res, err := r.Tick(ctx); err == nil || res.Rotated {
		t.Fatal("a failed add must be an error")
	}
	if _, err := keys.Ring(ctx); err == nil {
		t.Fatal("a failed add must not change the ring")
	}
}

// Two janitor runs at the same time. Run B lists the versions, then run A
// adds a version, then run B reads. Run B must not rotate the ring of run
// A: that moves the seal key on by 2 keys, and the newest ring then has
// no key for a queued value of the seal key before run A.
func TestSealRotationConcurrentTick(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ctx := context.Background()
	st := &fakeSealStore{now: clock}
	r0 := SealRing{randKey(t)}
	r0, _ = r0.Rotate(nil)
	r0, _ = r0.Rotate(nil) // [A B C], seal key B
	st.add(r0.String(), now)
	now = now.Add(25 * time.Hour)
	queued, err := r0.Seal("JIT", nil) // a queued value of the seal key B
	if err != nil {
		t.Fatal(err)
	}
	// Run A adds [N A B], seal key A, after the list of run B.
	ra, _ := r0.Rotate(nil)
	st.beforeRead = func() { st.add(ra.String(), now) }
	b := &SealRotation{Store: st, Every: 24 * time.Hour, Now: clock}
	if _, err := b.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	newest, err := ParseSealRing(st.values[strconv.Itoa(st.n)])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newest.Open(queued); err != nil {
		t.Fatalf("the newest ring (version %d) cannot open a queued value: %v", st.n, err)
	}
	if SealKeyID(newest.SealKey()) != SealKeyID(r0[0]) {
		t.Fatal("the seal key moved on by more than one key")
	}
}
