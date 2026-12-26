// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"f-0123456789ab", true},
		{"p-abcdef012345", true},
		{"", false},
		{"x-0123456789ab", false},
		{"F-0123456789ab", false},
		{"P-0123456789ab", false},
		{"f-0123456789AB", false},
		{"f-0123456789ag", false},
		{"f-0123456789a", false},
		{"f-0123456789abc", false},
		{"f0123456789abc", false},
		{"f-0123456789ab\n", false},
		{" f-0123456789ab", false},
	}
	for _, tc := range cases {
		if got := ValidID(tc.id); got != tc.want {
			t.Errorf("ValidID(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestScopeString(t *testing.T) {
	cases := []struct {
		name  string
		scope Scope
		want  string
	}{
		{"install", Scope{}, "install"},
		{"install_with_key", Scope{Key: "go-mod"}, "install [go-mod]"},
		{"repo_only", Scope{Repo: "acme/api"}, "acme/api"},
		{"repo_and_workflow", Scope{Repo: "acme/api", Workflow: "ci.yml"}, "acme/api / ci.yml"},
		{"repo_and_job", Scope{Repo: "acme/api", Job: "build"}, "acme/api / build"},
		{"workflow_and_job", Scope{Workflow: "ci.yml", Job: "build"}, "ci.yml / build"},
		{"full_without_key", Scope{Repo: "acme/api", Workflow: "ci.yml", Job: "build"}, "acme/api / ci.yml / build"},
		{"full_with_key", Scope{Repo: "acme/api", Workflow: "ci.yml", Job: "build", Key: "Linux-go"}, "acme/api / ci.yml / build [Linux-go]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.scope.String(); got != tc.want {
				t.Errorf("%+v.String() = %q, want %q", tc.scope, got, tc.want)
			}
		})
	}
}

func TestToolError(t *testing.T) {
	cases := []struct {
		err  ToolError
		want string
	}{
		{ToolError{Code: "invalid_argument", Message: "bad finding id"}, "invalid_argument: bad finding id"},
		{ToolError{Code: "not_found", Message: "f-0123456789ab"}, "not_found: f-0123456789ab"},
		{ToolError{Code: "denied", Message: "scope read cannot propose"}, "denied: scope read cannot propose"},
	}
	for _, tc := range cases {
		var e error = &tc.err
		if got := e.Error(); got != tc.want {
			t.Errorf("Error() = %q, want %q", got, tc.want)
		}
	}
}

func TestToolsSchemas(t *testing.T) {
	tools := Tools()
	wantSpecs := []struct {
		name     string
		readOnly bool
		required []string
		props    []string
	}{
		{"list_findings", true, nil, []string{"status", "rule", "repo", "include_inactive", "limit", "sort", "ignore_markers"}},
		{"get_finding", true, []string{"id"}, []string{"id", "ignore_markers"}},
		{"query_jobs", true, []string{"repo"}, []string{"repo", "workflow", "job", "since_days", "limit"}},
		{"get_workflow_file", true, []string{"repo", "path"}, []string{"repo", "path", "ref"}},
		{"propose_change", false, []string{"finding_id", "explanation", "confidence", "patch"}, []string{"finding_id", "explanation", "confidence", "patch", "expected", "risks"}},
	}
	if len(tools) != len(wantSpecs) {
		t.Fatalf("len(Tools()) = %d, want %d", len(tools), len(wantSpecs))
	}
	for i, w := range wantSpecs {
		spec := tools[i]
		t.Run(w.name, func(t *testing.T) {
			if spec.Name != w.name {
				t.Fatalf("tool[%d].Name = %q, want %q", i, spec.Name, w.name)
			}
			if spec.ReadOnly != w.readOnly {
				t.Errorf("ReadOnly = %v, want %v", spec.ReadOnly, w.readOnly)
			}
			if strings.TrimSpace(spec.Description) == "" {
				t.Error("empty Description")
			}
			if spec.InputSchema["type"] != "object" || spec.InputSchema["additionalProperties"] != false {
				t.Errorf("InputSchema header = %+v", spec.InputSchema)
			}
			gotReq, hasReq := spec.InputSchema["required"]
			if w.required == nil {
				if hasReq {
					t.Errorf("unexpected required = %v", gotReq)
				}
			} else {
				reqSlice, ok := gotReq.([]string)
				if !ok || !slices.Equal(reqSlice, w.required) {
					t.Errorf("required = %v, want %v", gotReq, w.required)
				}
			}
			props, ok := spec.InputSchema["properties"].(map[string]any)
			if !ok {
				t.Fatalf("properties type %T", spec.InputSchema["properties"])
			}
			for _, p := range w.props {
				if _, ok := props[p]; !ok {
					t.Errorf("missing property %q", p)
				}
			}
			if len(props) != len(w.props) {
				t.Errorf("len(properties) = %d, want %d", len(props), len(w.props))
			}
			b, err := json.Marshal(spec)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if strings.Contains(string(b), "ReadOnly") || strings.Contains(string(b), "read_only") {
				t.Errorf("ReadOnly leaked into JSON: %s", b)
			}
		})
	}

	// Check integer bounds and enum constraints on list_findings, query_jobs, and propose_change.
	listProps := tools[0].InputSchema["properties"].(map[string]any)
	lim := listProps["limit"].(map[string]any)
	if lim["minimum"] != 1 || lim["maximum"] != MaxListFindings {
		t.Errorf("list_findings limit = %v", lim)
	}
	if !slices.Equal(listProps["status"].(map[string]any)["enum"].([]string), Statuses) {
		t.Errorf("list_findings status enum = %v", listProps["status"])
	}

	queryProps := tools[2].InputSchema["properties"].(map[string]any)
	days := queryProps["since_days"].(map[string]any)
	if days["minimum"] != 1 || days["maximum"] != MaxQueryDays {
		t.Errorf("query_jobs since_days = %v", days)
	}
	qlim := queryProps["limit"].(map[string]any)
	if qlim["minimum"] != 1 || qlim["maximum"] != MaxQueryJobs {
		t.Errorf("query_jobs limit = %v", qlim)
	}

	propProps := tools[4].InputSchema["properties"].(map[string]any)
	patchProps := propProps["patch"].(map[string]any)["properties"].(map[string]any)
	edits := patchProps["edits"].(map[string]any)
	if edits["minItems"] != 1 || edits["maxItems"] != MaxEdits {
		t.Errorf("propose_change edits bounds = %v", edits)
	}
	risks := propProps["risks"].(map[string]any)
	if risks["maxItems"] != MaxRisks {
		t.Errorf("propose_change risks bounds = %v", risks)
	}
}

func TestWireJSONOmitZero(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rec := Record{
		Finding:   Finding{ID: "f-0123456789ab", Rule: "rightsize", Kind: "cost", Scope: Scope{Repo: "acme/api"}, Metric: "cost_usd"},
		Status:    StatusNew,
		Active:    true,
		FirstSeen: at,
		LastSeen:  at,
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "changed_at") {
		t.Errorf("zero ChangedAt must be omitted: %s", b)
	}
	rec.ChangedAt = at.Add(time.Hour)
	b, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"changed_at":"2026-12-01T13:00:00Z"`) {
		t.Errorf("non-zero ChangedAt missing: %s", b)
	}
}
