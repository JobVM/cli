// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.tasks-completion: the completion queues of Terraform
// tasks_completion_queue_shards (JOBVM_TASKS_COMPLETION_QUEUE). The
// cleanup, swap, sticky, rerun, cancelstop, freestop and prestart-expire
// tasks go to these queues, so that the error answers of launch tasks
// cannot delay them
// (a study). All calls are read-only.
//
// PASS: each queue exists, is RUNNING, and the controller can enqueue to
// it. SKIP: the queues are RUNNING, but the account cannot read the
// enqueue right. WARN: JOBVM_TASKS_COMPLETION_QUEUE is not set (an older Terraform
// module): the completion tasks use the launch queues. FAIL: a queue is
// missing or not RUNNING, or the controller cannot enqueue to it.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

// CompletionQueues are the full names of the completion queues. Empty:
// the completion tasks use the launch queues.
func (f *Facts) CompletionQueues() []string {
	var out []string
	for _, q := range strings.Split(f.Get("JOBVM_TASKS_COMPLETION_QUEUE", ""), ",") {
		if q = strings.TrimSpace(q); q != "" {
			out = append(out, q)
		}
	}
	return out
}

func (c *Checker) tasksCompletion(ctx context.Context) provider.Result {
	qs := c.F.CompletionQueues()
	if len(qs) == 0 {
		return warn("terraform apply the current module (it makes the completion queues and sets JOBVM_TASKS_COMPLETION_QUEUE)",
			"no completion queues: the cleanup, swap, sticky, rerun, cancelstop, freestop and prestart-expire tasks use the launch queues, and the error back-off of launch tasks can delay them")
	}
	r := pass("%d completion queues RUNNING, controller can enqueue", len(qs))
	for _, q := range qs {
		var queue struct {
			State string `json:"state"`
		}
		if err := c.API.Get(ctx, tasksAPI+q, &queue); err != nil {
			if IsNotFound(err) {
				return fail("terraform apply", "completion queue %s not found", lastPart(q))
			}
			return c.apiErr("get queue "+lastPart(q), err)
		}
		if queue.State != "RUNNING" {
			return fail("gcloud tasks queues resume "+lastPart(q), "completion queue %s is %s", lastPart(q), queue.State)
		}
		switch can, unread := c.canEnqueue(ctx, q); {
		case can:
		case unread != "":
			r.Status = core.Worse(r.Status, provider.Skip)
			r.Reason = fmt.Sprintf("%d completion queues RUNNING; the enqueue right of the controller is not checked: %s", len(qs), unread)
		default:
			return fail("grant roles/cloudtasks.enqueuer to "+c.F.ControllerSA(), "controller cannot enqueue to %s", lastPart(q))
		}
		tasks, err := ListTasks(ctx, c.API, q)
		if err != nil {
			r.Details = append(r.Details, r.ReadErrors.Line(lastPart(q)+": list tasks: "+err.Error()))
			if len(tasks) == 0 && !errors.Is(err, pages.ErrIncomplete) {
				continue
			}
			// A part of the tasks is never a PASS.
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("the check cannot read all tasks of the queue %s (at least %d)", lastPart(q), len(tasks))
			r.Fix = c.taskFix()
		}
		retried := 0
		for _, t := range tasks {
			if t.DispatchCount >= 3 {
				retried++
			}
		}
		r.Details = append(r.Details, fmt.Sprintf("%s: %s%d tasks, %d retried 3+ times", lastPart(q), atLeast(err), len(tasks), retried))
		if retried > 0 {
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("tasks of the queue %s failed 3 times or more", lastPart(q))
			r.Fix = c.taskFix()
		}
	}
	return r
}
