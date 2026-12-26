// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// meetAPI holds each read of a launch queue until n of them run.
type meetAPI struct {
	*fakeAPI
	n    int
	mu   sync.Mutex
	in   int
	met  chan struct{}
	late bool
}

func (m *meetAPI) Get(ctx context.Context, url string, out any) error {
	if strings.HasPrefix(url, tasksAPI+queue+"-s") && !strings.Contains(url, "/tasks?") {
		m.mu.Lock()
		if m.in++; m.in == m.n {
			close(m.met)
		}
		m.mu.Unlock()
		select {
		case <-m.met:
		case <-time.After(5 * time.Second):
			m.mu.Lock()
			m.late = true
			m.mu.Unlock()
		}
	}
	return m.fakeAPI.Get(ctx, url, out)
}

// The check reads the 16 launch queues of the default at the same time,
// and the details keep the order of the queues.
func TestTasksReadsQueuesTogether(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	var qs []string
	for i := range 16 {
		q := fmt.Sprintf("%s-s%02d", queue, i)
		qs = append(qs, q)
		f.set("GET", tasksAPI+q, map[string]any{"state": "RUNNING"})
		f.set("GET", tasksAPI+q+"/tasks", map[string]any{})
	}
	c := checker(t, f, srv, nil)
	c.F.Env["JOBVM_TASKS_QUEUE"] = strings.Join(qs, ",")
	m := &meetAPI{fakeAPI: f, n: togetherLimit, met: make(chan struct{})}
	c.API = m
	r := runCheck(t, c, "gcp.tasks")
	want(t, r, provider.Pass, "16 launch queues RUNNING")
	if m.late {
		t.Error("the queues were read one after the other")
	}
	for i, d := range r.Details {
		if !strings.HasPrefix(d, lastPart(qs[i])+": ") {
			t.Errorf("detail %d is %q, want the queue %s", i, d, lastPart(qs[i]))
		}
	}
}
