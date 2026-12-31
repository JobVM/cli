// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package imageage

import (
	"context"
	"sync"
	"testing"
	"time"
)

type chanSource struct {
	mu    sync.Mutex
	calls int
	first chan struct{}
	wait  chan struct{}
}

func (s *chanSource) Images(ctx context.Context) ([]Image, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.mu.Unlock()
	if n == 1 {
		close(s.first)
		<-s.wait
		return []Image{{Family: "f", Name: "old", Created: time.Unix(100, 0)}}, nil
	}
	return []Image{{Family: "f", Name: "new", Created: time.Unix(200, 0)}}, nil
}

func TestIter68StaleTickDoesNotOverwriteNewer(t *testing.T) {
	src := &chanSource{first: make(chan struct{}), wait: make(chan struct{})}
	tr := &Tracker{Source: src, Interval: time.Hour}

	done1 := make(chan error, 1)
	go func() { done1 <- tr.Tick(context.Background()) }()
	<-src.first

	tr.NoteRunnerDeprecated(time.Unix(150, 0))
	if err := tr.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(src.wait)
	if err := <-done1; err != nil {
		t.Fatal(err)
	}
	lines := tr.Lines()
	if len(lines) != 1 || lines[0].Image != "new" {
		t.Fatalf("Lines = %+v, want newer image preserved", lines)
	}
}
