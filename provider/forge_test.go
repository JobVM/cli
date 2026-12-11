// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"strings"
	"testing"
)

// A runner credential never shows its secret in a text form.
func TestRunnerCredentialRedacts(t *testing.T) {
	c := RunnerCredential{Scope: ScopeJob, RunnerID: 9, Name: "jobvm-1", Secret: "top-secret"}
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprint(&c), c.LogValue().String()} {
		if strings.Contains(s, "top-secret") || !strings.Contains(s, "jobvm-1") || !strings.Contains(s, "(redacted)") {
			t.Errorf("text form %q", s)
		}
	}
	if s := fmt.Sprint(RunnerCredential{}); !strings.Contains(s, "Secret:(none)") {
		t.Errorf("empty secret: %q", s)
	}
}
