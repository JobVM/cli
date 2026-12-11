// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

// Pull request creation: an interface only. This release has no
// implementation and makes no GitHub write.
//
// The plan: a console page lists the repositories and their workflows,
// shows the diff of each file (Plan), and opens the pull request. The
// PR-writing GitHub App opens it: a separate App with "contents: write"
// and "pull requests: write", the same App that the optimizer draft pull
// requests will use. The runner App of JobVM keeps its permissions; it
// never gets a write permission for contents or pull requests.

import (
	"context"
	"strconv"
)

// PRRequest is one migration pull request.
type PRRequest struct {
	Owner, Repo string
	Base        string // the base branch; empty: the default branch
	Branch      string // the new branch, for example "jobvm/migrate-runs-on"
	Title, Body string
	// Files are the changed files of the plan. An opener writes only the
	// files with FileResult.Changed().
	Files []FileResult
}

// PRResult is the pull request that an opener made.
type PRResult struct {
	Number int
	URL    string
}

// PROpener opens a pull request with the patches of a plan. There is no
// implementation yet (see the comment at the top of this file).
type PROpener interface {
	OpenPR(ctx context.Context, req PRRequest) (PRResult, error)
}

// PRBody returns the default text of a migration pull request: the
// summary of the plan.
func PRBody(s Summary) string {
	b := "This pull request changes the `runs-on` labels to JobVM labels (`jobvm migrate`).\n\n"
	b += "| Old | New | Source | Jobs |\n| --- | --- | --- | --- |\n"
	for _, m := range s.Mappings {
		b += "| `" + m.Old + "` | `" + m.New + "` | " + m.Source + " | " + strconv.Itoa(m.Count) + " |\n"
	}
	if len(s.Warnings) > 0 {
		b += "\nRead before the merge:\n\n"
		for _, w := range s.Warnings {
			b += "- " + w + "\n"
		}
	}
	return b
}
