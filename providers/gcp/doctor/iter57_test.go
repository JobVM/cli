// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type blockingAPI struct {
	started chan struct{}
	release chan struct{}
}

func (b blockingAPI) Get(ctx context.Context, url string, out any) error {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.release
	return json.Unmarshal([]byte(`{"ok":true}`), out)
}

func (b blockingAPI) Post(ctx context.Context, url string, in, out any) error {
	<-b.release
	return nil
}

func TestIter57CostNonFinite(t *testing.T) {
	for _, s := range []string{"NaN", "Inf", "-Inf"} {
		if got := num64(s); got != 0 {
			t.Errorf("num64(%q) = %v, want 0", s, got)
		}
		if got := bqTime(s); !got.IsZero() {
			t.Errorf("bqTime(%q) = %v, want zero", s, got)
		}
	}
	if got := bqTime("1e30"); !got.IsZero() {
		t.Errorf("bqTime(1e30) = %v, want zero", got)
	}
}

func TestIter57ShareReadsRespectsContext(t *testing.T) {
	b := blockingAPI{started: make(chan struct{}), release: make(chan struct{})}
	s := ShareReads(b, 1)

	firstDone := make(chan error, 1)
	go func() {
		var out map[string]bool
		firstDone <- s.Get(context.Background(), "https://example/1", &out)
	}()
	<-b.started

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	var out map[string]bool
	if err := s.Get(ctx, "https://example/2", &out); err != context.DeadlineExceeded {
		t.Fatalf("second Get err = %v, want DeadlineExceeded", err)
	}
	close(b.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first Get err = %v", err)
	}
}
