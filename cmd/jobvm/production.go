// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
)

// The production settings of jobvm init --production and jobvm install
// --production. productionBlock (production_gen.go) is a copy of the
// block between the two marker lines of
// terraform/examples/production/main.tf. TestProductionExample keeps the
// copy the same as the example; "go generate ./cmd/jobvm" writes it
// again.

// productionUsage is the help text of the flag --production of jobvm
// init and jobvm install.
var productionUsage = docsurl.Links("gcp: write the recommended production settings (examples/production of the module, docs/golden-setup.md) in place of the knobs; then set the lines with \"# \" in front that need your values")

// productionStep is the next step after a main.tf with the production
// settings.
const productionStep = "Read the production settings in main.tf. Set the lines with \"# \" in front that apply to you: the overflow regions, the full image, your own images, the service accounts, the vCPU cap, the alert e-mail addresses, the canary repository and the license ID. Change the spend limits to your numbers."

// The example values of the production example. The CLI replaces them
// with the values of the install.
const (
	productionExampleProject = "acme-ci-prod"
	productionExampleOwner   = "acme"
)

// reProductionKey finds the variable of one paragraph of the block: the
// first line "NAME =" or "# NAME =" (a line to turn on).
var reProductionKey = regexp.MustCompile(`(?m)^\s*(?:#\s*)?([a-z][a-z0-9_]*)\s*=`)

// productionKey returns the variable of a paragraph, or "" for a
// paragraph without one (the marker lines).
func productionKey(p string) string {
	m := reProductionKey.FindStringSubmatch(p)
	if m == nil {
		return ""
	}
	return m[1]
}

// productionValue returns the value that --production sets for a
// variable with a one-line value, or "" when it does not set the variable.
func productionValue(name string) string {
	for _, l := range strings.Split(productionBlock, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(stripComment(v))
		}
	}
	return ""
}

// productionLines returns the production settings for the module block
// of main.tf. It leaves out a paragraph whose variable the CLI already
// wrote (in set), for example egress after --egress, so that no variable
// is set two times.
func productionLines(project, owner string, set map[string]bool) string {
	r := strings.NewReplacer(
		productionExampleProject, project,
		`"`+productionExampleOwner+`/`, `"`+owner+`/`,
	)
	var out []string
	for _, p := range strings.Split(strings.TrimRight(productionBlock, "\n"), "\n\n") {
		if k := productionKey(p); k != "" && set[k] {
			continue
		}
		out = append(out, r.Replace(p))
	}
	return strings.Join(out, "\n\n") + "\n"
}
