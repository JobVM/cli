// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

// longListAPI is an API whose task lists and service account lists have 60
// pages of 100 entries. The tasks failed tries times. empty: the pages have no
// task and give the same page token.
type longListAPI struct {
	page, tries int
	empty       bool
}

func (a *longListAPI) Get(_ context.Context, u string, out any) error {
	m := map[string]any{}
	switch {
	case strings.Contains(u, "/tasks?"):
		a.page++
		var ts []map[string]any
		for i := range 100 {
			ts = append(ts, map[string]any{"name": fmt.Sprint("t", a.page, "-", i), "createTime": now.Add(-time.Minute), "dispatchCount": a.tries})
		}
		if a.empty {
			m["nextPageToken"] = "again"
			break
		}
		m["tasks"] = ts
	case strings.Contains(u, "/serviceAccounts?"):
		a.page++
	case strings.Contains(u, "/queues/"):
		m["state"] = "RUNNING"
	}
	if a.page > 0 && a.page < 60 && !a.empty {
		m["nextPageToken"] = fmt.Sprint("p", a.page)
	}
	b, _ := json.Marshal(m)
	return json.Unmarshal(b, out)
}

func (a *longListAPI) Post(_ context.Context, _ string, _, out any) error {
	return json.Unmarshal([]byte(`{"bindings":[{"role":"roles/cloudtasks.enqueuer","members":["serviceAccount:jobvm-controller@p1.iam.gserviceaccount.com"]}]}`), out)
}

// TestLongListNoPass: a list with more pages than the limit never gives a
// PASS, and the text has "at least".
func TestLongListNoPass(t *testing.T) {
	const q = "projects/p1/locations/r/queues/q"
	facts := &Facts{Project: "p1", Region: "r", Name: "jobvm", Env: map[string]string{"JOBVM_TASKS_COMPLETION_QUEUE": q}}
	runs := map[string]func(*Checker) provider.Result{
		"tasks":            func(c *Checker) provider.Result { return c.launchQueue(t.Context(), q) },
		"completion tasks": func(c *Checker) provider.Result { return c.tasksCompletion(t.Context()) },
	}
	for name, run := range runs {
		for _, tries := range []int{0, 9} {
			r := run(&Checker{API: &longListAPI{tries: tries}, F: facts, Now: func() time.Time { return now }})
			if text := r.Reason + strings.Join(r.Details, "\n"); r.Status != provider.Warn || r.Fix == "" || !strings.Contains(text, "at least 5000 tasks") {
				t.Errorf("%s, %d tries: %s %q %q", name, tries, r.Status, r.Reason, r.Details)
			}
		}
	}
	for name, run := range runs {
		r := run(&Checker{API: &longListAPI{empty: true}, F: facts, Now: func() time.Time { return now }})
		if r.Status != provider.Warn || r.Fix == "" || !strings.Contains(r.Reason, "cannot read all tasks") {
			t.Errorf("%s, empty pages: %s %q %q", name, r.Status, r.Reason, r.Details)
		}
	}
	p := &Preflight{API: &longListAPI{}, Project: "p1", Region: "r", Name: "jobvm"}
	if r := p.installsPre(t.Context()); r.Status != provider.Warn || !strings.Contains(r.Reason, "not all service accounts") {
		t.Errorf("installs: %s %q %q", r.Status, r.Reason, r.Details)
	}
	ts, err := ListTasks(t.Context(), &longListAPI{}, q)
	if len(ts) != 5000 || !errors.Is(err, pages.ErrIncomplete) {
		t.Errorf("%d tasks, %v", len(ts), err)
	}
}
