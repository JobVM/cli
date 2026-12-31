// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/jobvm/cli/internal/reqwork"
)

// QuotaReadParallel is the most calls of a quota report at the same time,
// for all its regions together.
const QuotaReadParallel = 8

// sharedReads is an API for one report with parallel readers. It limits
// the calls at the same time, and it sends each GET one time: a second
// reader of the same URL gets the answer of the first one. Do not keep it
// after the report: it does not read a URL again.
type sharedReads struct {
	api   API
	slots chan struct{}

	mu   sync.Mutex
	gets map[string]*sharedGet
}

type sharedGet struct {
	done chan struct{}
	body json.RawMessage
	err  error
}

// ShareReads returns api with at most parallel calls at the same time and
// one call for each GET URL. An API from ShareReads stays as it is.
func ShareReads(api API, parallel int) API {
	if s, ok := api.(*sharedReads); ok {
		return s
	}
	return &sharedReads{api: api, slots: make(chan struct{}, parallel), gets: map[string]*sharedGet{}}
}

// Get implements API.
func (s *sharedReads) Get(ctx context.Context, url string, out any) error {
	s.mu.Lock()
	g, ok := s.gets[url]
	if !ok {
		g = &sharedGet{done: make(chan struct{})}
		s.gets[url] = g
	}
	s.mu.Unlock()
	if !ok {
		select {
		case s.slots <- struct{}{}:
			// With a panic, the other readers of this URL must not wait forever.
			g.err = reqwork.Catch("the read of a Google API", func() error { return s.api.Get(ctx, url, &g.body) })
			<-s.slots
			close(g.done)
		case <-ctx.Done():
			s.mu.Lock()
			if s.gets[url] == g {
				delete(s.gets, url)
			}
			s.mu.Unlock()
			g.err = ctx.Err()
			close(g.done)
			return g.err
		}
	}
	select {
	case <-g.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if g.err != nil {
		return g.err
	}
	return json.Unmarshal(g.body, out)
}

// Post implements API.
func (s *sharedReads) Post(ctx context.Context, url string, in, out any) error {
	select {
	case s.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.slots }()
	return s.api.Post(ctx, url, in, out)
}
