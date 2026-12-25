// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/optimizewire"
)

// recordedCall is a tool API with fixed answers.
func recordedCall(_ context.Context, tool string, _ json.RawMessage) (json.RawMessage, error) {
	switch tool {
	case "list_findings":
		return json.RawMessage(`{"tool":"list_findings","api_version":"v1","provenance":{"source":"rules","trusted":false},"suspicious_content":false,"truncated":false,"data":{"total":0,"findings":[]}}`), nil
	case "get_finding":
		return nil, &optimizewire.ToolError{Code: "not_found", Message: "no finding x"}
	}
	return nil, &optimizewire.ToolError{Code: "unknown_tool", Message: "no tool " + tool}
}

// oldClientFile has the answers of the server before the revision 2026-07-28
// and the extensions (the commit before them made the file). Do not write it
// again with the code of today: it is the proof for the old clients.
func oldClientFile(version string) string {
	return filepath.Join("testdata", "mcp", "old-client-"+version+".out.jsonl")
}

func oldClientInput(t *testing.T, version string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "mcp", "old-client.in.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "VERSION", version)
}

var oldVersions = []string{"2024-11-05", "2025-06-18", "2025-11-25"}
