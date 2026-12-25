// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package firstjob makes the first workflow of a new install: its text, and
// the GitHub address that opens a new file with this text. The setup page and
// the CLI use it.
package firstjob

import "net/url"

// File is the path of the workflow in the repository.
const File = ".github/workflows/jobvm.yml"

// Label is the runs-on label for a small job. A job without env=ENV goes to
// the install with the default env.
func Label(env string) string {
	if env == "" || env == "production" {
		return "jobvm/cpu=2"
	}
	return "jobvm/cpu=2/env=" + env
}

// Workflow is the text of the workflow. The README has the same text.
func Workflow(env string) string {
	return `name: JobVM test
on: push
jobs:
  hello:
    runs-on: ` + Label(env) + `
    steps:
      - run: echo "Hello from $(hostname)"
`
}

// URL opens a new file with the workflow in the default branch of owner/repo.
// The user reads it and commits it on GitHub. web is the address of GitHub,
// for example "https://github.com".
func URL(web, owner, repo, env string) string {
	return web + "/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/new/HEAD?" +
		url.Values{"filename": {File}, "value": {Workflow(env)}}.Encode()
}
