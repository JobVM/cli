// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

// The workflow of a group. The field workflow of an event is the name in
// the workflow_job webhook, and GitHub sends the run name there when the
// workflow has run-name (internal/server/historykey.go). A run name can
// change in each run, so one workflow file looked like many workflows with
// one job each, and no group got the MinJobs jobs of a suggestion.

import (
	"path"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// WorkflowPath is details.workflow_path of an event, without the "@ref" that
// GitHub can add; "" when the event has none.
func WorkflowPath(r events.Record) string {
	p, _ := r.Details["workflow_path"].(string)
	p, _, _ = strings.Cut(p, "@")
	return p
}

// workflow is the workflow part of a group: name is the text for a person,
// and names is the count of the run names of the file path, or 0 for one
// name.
type workflow struct {
	name, path string
	names      int
}

// WorkflowFiles keeps the newest workflow file of each repository and
// workflow name. An event of an older release has no file: it takes the
// file of a newer event with the same name.
type WorkflowFiles map[[2]string]workflowFile

type workflowFile struct {
	at   time.Time
	path string
}

// Add takes the file of one job. An empty path changes nothing.
func (m WorkflowFiles) Add(at time.Time, repo, name, path string) {
	k := [2]string{repo, name}
	if old, ok := m[k]; path != "" && (!ok || at.After(old.at)) {
		m[k] = workflowFile{at, path}
	}
}

// Of is the file of a workflow name; "": not known.
func (m WorkflowFiles) Of(repo, name string) string { return m[[2]string{repo, name}].path }

// workflowsOf gives the workflow of each job. A file with one name keeps
// its name, also when two files have the same name: the groups and the IDs
// of the findings are then those of the name. A file with more names is one
// workflow, and its text is the file name.
func workflowsOf(jobs Jobs) []workflow {
	files := WorkflowFiles{}
	for j := range jobs.All() {
		files.Add(j.At, j.Repo, j.Workflow, j.WorkflowPath)
	}
	pathOf := func(j Job) string {
		if j.WorkflowPath != "" {
			return j.WorkflowPath
		}
		return files.Of(j.Repo, j.Workflow)
	}
	names := map[[2]string]map[string]bool{} // repository and file: the names
	for j := range jobs.All() {
		if p := pathOf(j); p != "" {
			k := [2]string{j.Repo, p}
			if names[k] == nil {
				names[k] = map[string]bool{}
			}
			names[k][j.Workflow] = true
		}
	}
	out := make([]workflow, jobs.Len())
	i := -1
	for j := range jobs.All() {
		i++
		p := pathOf(j)
		if n := len(names[[2]string{j.Repo, p}]); n > 1 {
			out[i] = workflow{path.Base(p), p, n}
		} else {
			out[i] = workflow{name: j.Workflow, path: files.Of(j.Repo, j.Workflow)}
		}
	}
	return out
}
