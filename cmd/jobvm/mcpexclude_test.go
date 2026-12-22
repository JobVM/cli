// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/optimizewire"
)

// TestMCPExcludeIgnoresCase: --exclude also covers a repository name with
// other letters, because GitHub names do not have a letter case.
func TestMCPExcludeIgnoresCase(t *testing.T) {
	g := &mcpGuard{API: &consoleAPI{}, Scope: optimizewire.ScopeRead, Exclude: []string{"acme/Secret"}}
	if !g.excluded("ACME/secret") || g.excluded("acme/web") || g.excluded("") {
		t.Error("excluded: the letter case has an effect")
	}
	old := mcpDoctorCmd
	t.Cleanup(func() { mcpDoctorCmd = old })
	var line string
	mcpDoctorCmd = func(_ context.Context, a []string, out io.Writer) (int, error) {
		line = strings.Join(a, " ")
		io.WriteString(out, "{}")
		return 0, nil
	}
	if _, err := doctorViaCLI(common{repos: multi{"acme/secret", "acme/web"}}, g.Exclude)(context.Background(), "github", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line, "secret") || !strings.Contains(line, "acme/web") {
		t.Errorf("doctor args %s", line)
	}
}
