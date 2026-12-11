// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// fakeAPI answers Google API calls in tests. get maps a URL prefix to a
// value; logs maps a filter part to log entries for entries:list.
type fakeAPI struct {
	mu    sync.Mutex
	get   map[string]any
	logs  map[string][]map[string]any
	calls []string
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{get: map[string]any{}, logs: map[string][]map[string]any{}}
}

func decodeInto(v any, out any) error {
	if err, ok := v.(error); ok {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (f *fakeAPI) Get(_ context.Context, url string, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, "GET "+url)
	f.mu.Unlock()
	// The longest matching prefix wins.
	best := ""
	for k := range f.get {
		if strings.HasPrefix(url, k) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return &gcpdoctor.HTTPError{Code: 404, Msg: "fake: no answer for " + url}
	}
	return decodeInto(f.get[best], out)
}

func (f *fakeAPI) Post(_ context.Context, url string, in any, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, "POST "+url)
	f.mu.Unlock()
	if !strings.HasSuffix(url, "entries:list") {
		return fmt.Errorf("fake: POST %s", url)
	}
	body, _ := in.(map[string]any)
	filter, _ := body["filter"].(string)
	var entries []map[string]any
	for k, es := range f.logs {
		if strings.Contains(filter, k) {
			entries = append(entries, es...)
		}
	}
	return decodeInto(map[string]any{"entries": entries}, out)
}
