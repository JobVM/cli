// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/labels"
)

type nopCompute struct{}

func (nopCompute) Insert(context.Context, VMRequest) error         { return nil }
func (nopCompute) Find(context.Context, string) (*Instance, error) { return nil, nil }
func (nopCompute) List(context.Context) ([]Instance, error)        { return nil, nil }
func (nopCompute) Delete(context.Context, string, string) error    { return nil }
func (nopCompute) Health(context.Context) Result                   { return Result{Status: Pass, Reason: "ok"} }

type oneSizer struct{ name string }

func (o oneSizer) Candidates(labels.Spec, string) ([]Candidate, error) {
	return []Candidate{{MachineType: o.name}}, nil
}

type closingQueue struct{ closed *bool }

func (closingQueue) Enqueue(context.Context, string, string, []byte) error { return nil }
func (q closingQueue) Close() error                                        { *q.closed = true; return nil }

// keepRegistry restores the global registry at the end of the test. Then
// "go test -count=N" can register the test names again.
func keepRegistry(t *testing.T) {
	t.Helper()
	regMu.Lock()
	saved := map[Kind]map[string]any{}
	for k, m := range registry {
		saved[k] = maps.Clone(m)
	}
	regMu.Unlock()
	t.Cleanup(func() {
		regMu.Lock()
		defer regMu.Unlock()
		registry = saved
	})
}

func TestProviderRegistry(t *testing.T) {
	keepRegistry(t)
	f := Factory(func(context.Context, Deps) (*Set, error) { return &Set{}, nil })
	Register(KindProvider, "test-a", f)
	if _, err := LookupProvider("test-a"); err != nil {
		t.Fatal(err)
	}
	_, err := LookupProvider("nope")
	if err == nil || !strings.Contains(err.Error(), "test-a") {
		t.Fatalf("lookup of a missing provider: %v", err)
	}
	for _, bad := range []func(){
		func() { Register(KindProvider, "test-a", f) },                    // twice
		func() { Register(KindQueue, "q-bad", f) },                        // wrong factory type for the kind
		func() { Register(KindProvider, "p-bad", ComponentFactory(nil)) }, // wrong type
		func() { Register(KindSizer, "nil", nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("want a panic")
				}
			}()
			bad()
		}()
	}
}

type factsCompute struct{ nopCompute }

func (factsCompute) GuestFacts(context.Context, string, string) (map[string]string, error) {
	return map[string]string{"jobvm/timeline": "kernel=1"}, nil
}

// A preset that forgets the optional GuestFacts port still gets it from
// its Compute. The GCP preset forgot it: all job.timeline records of dev79
// had no guest phases.
func TestBuildGuestFactsFromCompute(t *testing.T) {
	keepRegistry(t)
	Register(KindProvider, "test-facts", Factory(func(context.Context, Deps) (*Set, error) {
		return &Set{Compute: factsCompute{}, Sizer: oneSizer{"x"}}, nil
	}))
	Register(KindProvider, "test-nofacts", Factory(func(context.Context, Deps) (*Set, error) {
		return &Set{Compute: nopCompute{}, Sizer: oneSizer{"x"}}, nil
	}))
	d := Deps{Getenv: func(string) string { return "" }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	set, err := Build(context.Background(), "test-facts", d)
	if err != nil {
		t.Fatal(err)
	}
	if set.GuestFacts == nil {
		t.Fatal("GuestFacts is nil; want the Compute of the preset")
	}
	if set, err = Build(context.Background(), "test-nofacts", d); err != nil || set.GuestFacts != nil {
		t.Fatalf("a Compute without guest facts: GuestFacts = %v, err = %v", set.GuestFacts, err)
	}
}

func TestBuildWithOverrides(t *testing.T) {
	keepRegistry(t)
	closed := false
	Register(KindProvider, "test-build", Factory(func(context.Context, Deps) (*Set, error) {
		return &Set{Compute: nopCompute{}, Sizer: oneSizer{"preset"}}, nil
	}))
	Register(KindSizer, "test-sizer", ComponentFactory(func(context.Context, Deps) (any, error) {
		return oneSizer{"override"}, nil
	}))
	Register(KindQueue, "test-queue", ComponentFactory(func(context.Context, Deps) (any, error) {
		return closingQueue{&closed}, nil
	}))
	Register(KindScheduler, "test-notscheduler", ComponentFactory(func(context.Context, Deps) (any, error) {
		return 42, nil
	}))
	env := map[string]string{"JOBVM_SIZER": "test-sizer", "JOBVM_QUEUE": "test-queue"}
	d := Deps{Getenv: func(k string) string { return env[k] }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	set, err := Build(context.Background(), "test-build", d)
	if err != nil {
		t.Fatal(err)
	}
	if mt, _, _ := Resolve(set.Sizer, labels.Defaults()); mt != "override" || set.Provider != "test-build" || set.Queue == nil {
		t.Fatalf("set = %+v", set)
	}
	if h := set.CheckHealth(context.Background()); h[KindCompute].Status != Pass || len(h) != 1 {
		t.Fatalf("health = %v", h)
	}
	if err := set.Close(); err != nil || !closed {
		t.Fatalf("close: %v %v", err, closed)
	}
	env = map[string]string{"JOBVM_SCHEDULER": "test-notscheduler"}
	if _, err := Build(context.Background(), "test-build", d); err == nil || !strings.Contains(err.Error(), "does not implement") {
		t.Fatalf("wrong port: %v", err)
	}
	env = map[string]string{"JOBVM_QUEUE": "missing"}
	if _, err := Build(context.Background(), "test-build", d); err == nil || !strings.Contains(err.Error(), "test-queue") {
		t.Fatalf("missing component: %v", err)
	}
}

func TestLateHandler(t *testing.T) {
	var l LateHandler
	done := make(chan int)
	go func() {
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/tasks/x", nil))
		done <- rec.Code
	}()
	time.Sleep(10 * time.Millisecond)
	l.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	if c := <-done; c != http.StatusTeapot {
		t.Fatalf("code %d", c)
	}
	var l2 LateHandler
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	l2.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("not ready: %d", rec.Code)
	}
}

func TestResolveEmpty(t *testing.T) {
	var z emptySizer
	if _, _, err := Resolve(z, labels.Defaults()); err == nil {
		t.Fatal("want an error")
	}
}

type emptySizer struct{}

func (emptySizer) Candidates(labels.Spec, string) ([]Candidate, error) { return nil, nil }

func TestTicker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var n atomic.Int32
	done := make(chan struct{})
	go func() {
		Ticker{Interval: 5 * time.Millisecond}.Run(ctx, func(context.Context) {
			if n.Add(1) == 3 {
				cancel()
			}
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ticker did not stop")
	}
	if n.Load() != 3 {
		t.Fatalf("ticks = %d", n.Load())
	}
}

func TestDepsEnv(t *testing.T) {
	d := Deps{Getenv: func(k string) string { return map[string]string{"A": "1"}[k] }}
	if d.Env("A", "x") != "1" || d.Env("B", "x") != "x" {
		t.Fatal("Env")
	}
}
