// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.tasks-completion: the completion queues of Terraform
// tasks_completion_queue_shards (JOBVM_TASKS_COMPLETION_QUEUE). The
// cleanup, swap, sticky, rerun, cancelstop, freestop and prestart-expire
// tasks go to these queues, so that the error answers of launch tasks
// cannot delay them
// (docs/research/cleanup-delay-2026-11-28.md). All calls are read-only.
//
// PASS: each queue exists, is RUNNING, and the controller can enqueue to
// it. WARN: JOBVM_TASKS_COMPLETION_QUEUE is not set (an older Terraform
// module): the completion tasks use the launch queues. FAIL: a queue is
// missing or not RUNNING, or the controller cannot enqueue to it.

import (
	"context"
	"fmt"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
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
	sa := "serviceAccount:" + c.F.ControllerSA()
	projectRight := false
	if p, err := c.projectPolicy(ctx); err == nil && hasRole(p.roles(sa), "roles/cloudtasks.enqueuer") {
		projectRight = true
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
			return apiErr("get queue "+lastPart(q), err)
		}
		if queue.State != "RUNNING" {
			return fail("gcloud tasks queues resume "+lastPart(q), "completion queue %s is %s", lastPart(q), queue.State)
		}
		if !projectRight {
			var qp policy
			if err := c.API.Post(ctx, tasksAPI+q+":getIamPolicy", map[string]any{}, &qp); err != nil || !hasRole(qp.roles(sa), "roles/cloudtasks.enqueuer") {
				return fail("grant roles/cloudtasks.enqueuer to "+c.F.ControllerSA(), "controller cannot enqueue to %s", lastPart(q))
			}
		}
		tasks, err := ListTasks(ctx, c.API, q)
		if err != nil {
			r.Details = append(r.Details, lastPart(q)+": list tasks: "+err.Error())
			continue
		}
		retried := 0
		for _, t := range tasks {
			if t.DispatchCount >= 3 {
				retried++
			}
		}
		r.Details = append(r.Details, fmt.Sprintf("%s: %d tasks, %d retried 3+ times", lastPart(q), len(tasks), retried))
		if retried > 0 {
			r.Status = core.Worse(r.Status, provider.Warn)
			r.Fix = "see the task errors in the controller logs"
		}
	}
	return r
}
