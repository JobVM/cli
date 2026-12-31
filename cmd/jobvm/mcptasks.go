// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"sync"
	"time"
)

// The Tasks extension (io.modelcontextprotocol/tasks, revision 2026-07-28).
// A read tool that does not end in taskGrace becomes a task when the client
// declared the extension in the request. The client then asks for the result
// with tasks/get. The store is in memory: the tools are read only, so a task
// that is lost with the process costs one new call.

// taskGrace is the time that a call has before it becomes a task. Tests
// change it.
var taskGrace = 2 * time.Second

const (
	taskTTLms  = 3600000
	taskPollMs = 2000
	maxTasks   = 64
)

// mcpTask is the state of one long tool call. The fields after done need the
// lock of the store.
type mcpTask struct {
	ID      string
	Created time.Time
	cancel  context.CancelFunc
	done    chan struct{} // closed at the end of the task

	Status  string // working, completed, failed, cancelled
	Updated time.Time
	Result  map[string]any
	Err     *rpcErr
}

type taskStore struct {
	mu sync.Mutex
	m  map[string]*mcpTask
}

// runOrTask runs a tool call. A short call gives its result.
func (s *mcpServer) runOrTask(ctx context.Context, run func(context.Context) (map[string]any, *rpcErr)) (map[string]any, *rpcErr) {
	var b [16]byte
	_, _ = io.ReadFull(rand.Reader, b[:])
	tctx, cancel := context.WithCancel(s.base)
	now := time.Now()
	t := &mcpTask{ID: "t-" + hex.EncodeToString(b[:]), Status: "working", Created: now, Updated: now, cancel: cancel, done: make(chan struct{})}
	go func() {
		res, rerr := run(tctx)
		if rerr == nil {
			res = s.modernResult(res)
		}
		status := "completed"
		if rerr != nil {
			status = "failed"
		}
		s.tasks.end(t, status, res, rerr)
		cancel()
	}()
	timer := time.NewTimer(taskGrace)
	defer timer.Stop()
	select {
	case <-t.done:
		cancel()
		return t.Result, t.Err
	case <-ctx.Done():
		cancel()
		return nil, &rpcErr{Code: rpcInternal, Message: "the request ended"}
	case <-timer.C:
	}
	if !s.tasks.add(t) { // too many tasks: the client waits for this one
		defer cancel()
		select {
		case <-t.done:
			return t.Result, t.Err
		case <-ctx.Done():
			return nil, &rpcErr{Code: rpcInternal, Message: "the request ended"}
		}
	}
	v, _ := s.tasks.view(t.ID)
	// The task can end between the timer and this line. The first answer has
	// no result: the client reads it with tasks/get.
	delete(v, "result")
	delete(v, "error")
	v["resultType"] = "task"
	return v, nil
}

// end stores the end of a task. The first end stays.
func (ts *taskStore) end(t *mcpTask, status string, res map[string]any, rerr *rpcErr) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t.Status != "working" {
		return
	}
	t.Status, t.Result, t.Err, t.Updated = status, res, rerr, time.Now()
	close(t.done)
}

// add keeps a task for tasks/get. It drops the expired tasks, and the oldest
// ended task when the store is full. false: the store is full of tasks that
// work.
func (ts *taskStore) add(t *mcpTask) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.m == nil {
		ts.m = map[string]*mcpTask{}
	}
	var old *mcpTask
	for id, o := range ts.m {
		switch {
		case time.Since(o.Created) > taskTTLms*time.Millisecond:
			o.cancel()
			delete(ts.m, id)
		case o.Status != "working" && (old == nil || o.Updated.Before(old.Updated)):
			old = o
		}
	}
	if len(ts.m) >= maxTasks {
		if old == nil {
			return false
		}
		delete(ts.m, old.ID)
	}
	ts.m[t.ID] = t
	return true
}

func (ts *taskStore) find(id string) *mcpTask {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.m[id]
}

// view is the task as the client sees it.
func (ts *taskStore) view(id string) (map[string]any, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.m[id]
	if t == nil || time.Since(t.Created) > taskTTLms*time.Millisecond {
		if t != nil {
			t.cancel()
			delete(ts.m, id)
		}
		return nil, false
	}
	v := map[string]any{"taskId": t.ID, "status": t.Status, "ttlMs": taskTTLms, "pollIntervalMs": taskPollMs,
		"createdAt": t.Created.UTC().Format(time.RFC3339), "lastUpdatedAt": t.Updated.UTC().Format(time.RFC3339)}
	switch t.Status {
	case "completed":
		v["result"] = t.Result
	case "failed":
		v["error"] = t.Err
	}
	return v, true
}

// cancelTask stops the work of a task that is not at its end.
func (ts *taskStore) cancelTask(id string) bool {
	t := ts.find(id)
	if t == nil {
		return false
	}
	ts.end(t, "cancelled", nil, nil)
	t.cancel()
	return true
}
