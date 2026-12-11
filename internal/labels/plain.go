// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

// Plain labels. Some jobs come from GitHub features that do not let the
// user write a JobVM label: Dependabot updates on self-hosted runners use
// the label "dependabot", and CodeQL default setup uses a label that the
// repository settings name (for example "code-scanning"). The install can
// map such a plain label to JobVM label parts:
//
//	JOBVM_PLAIN_LABELS={"dependabot":"cpu=2/ram=8","code-scanning":"cpu=4/ram=16/disk=100"}
//
// A job with a mapped plain label is a JobVM job, also without a "jobvm"
// label. A job without a mapped label is not, so the controller still
// ignores the other jobs. The runner registers with the job labels, so
// GitHub gives the runner the job that has the plain label.
// docs/dependabot-codeql.md tells how to use it.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

var plainLabels atomic.Pointer[map[string]string] // lower-case label -> parts

// plainLabelRe is the syntax of a plain label key: a GitHub runner label
// without "=" and "/", so that it cannot look like a JobVM or RunsOn label.
var plainLabelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}$`)

// reservedPlain are labels that a plain label map must not take. GitHub
// and other runners use them for many jobs, so a map entry would take
// jobs that are not for JobVM.
var reservedPlain = map[string]bool{
	Prefix: true, RunsOnPrefix: true,
	"self-hosted": true, "linux": true, "windows": true, "macos": true,
	"x64": true, "arm64": true, "arm": true,
}

// ParsePlainLabels reads the JSON object of JOBVM_PLAIN_LABELS. Each key is
// a plain label. Each value is JobVM label parts ("cpu=4/ram=16"), checked
// with Parse. Empty text gives an empty map.
func ParsePlainLabels(text string) (map[string]string, error) {
	out := map[string]string{}
	if strings.TrimSpace(text) == "" {
		return out, nil
	}
	var raw map[string]string
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return nil, fmt.Errorf("labels: plain labels: want a JSON object of strings: %w", err)
	}
	for k, v := range raw {
		key := strings.ToLower(strings.TrimSpace(k))
		if !plainLabelRe.MatchString(key) || reservedPlain[key] || strings.HasPrefix(key, "ubuntu-") {
			return nil, fmt.Errorf("labels: plain label %q: want a label of [a-z0-9_.-] that is not jobvm, runs-on, self-hosted, an OS, an arch or a GitHub-hosted name", k)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("labels: plain label %q is in the map twice", key)
		}
		parts := strings.Trim(strings.TrimSpace(v), "/")
		if _, err := Parse([]string{Prefix + "/" + parts}); err != nil {
			return nil, fmt.Errorf("labels: plain label %q: %w", key, err)
		}
		out[key] = parts
	}
	return out, nil
}

// SetPlainLabels sets the plain label map for this process (nil: none). The
// controller sets it from JOBVM_PLAIN_LABELS (Terraform variable
// plain_labels). The keys must be lower case, as ParsePlainLabels gives them.
func SetPlainLabels(m map[string]string) {
	if len(m) == 0 {
		plainLabels.Store(nil)
		return
	}
	c := make(map[string]string, len(m))
	for k, v := range m {
		c[k] = v
	}
	plainLabels.Store(&c)
}

// plainParts returns the parts of the lower-case label when the plain
// label map has it.
func plainParts(lower string) (string, bool) {
	m := plainLabels.Load()
	if m == nil {
		return "", false
	}
	v, ok := (*m)[lower]
	return v, ok
}
