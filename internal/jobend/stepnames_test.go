// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestParseStepNames(t *testing.T) {
	for _, bad := range []string{
		"",
		"not json",
		`{"v":2,"steps":{"__run":"Build"}}`,
		`{"v":1}`,
		`{"v":1,"steps":{}}`,
		`{"v":1,"steps":{"__run":"   ","":"empty"}}`,
		`{"v":1,"steps":{"a":{"nested":"x"}}}`,
		`{"v":1,"steps":{"__run":"` + strings.Repeat("x", maxStepNamesBytes) + `"}}`,
	} {
		if got := ParseStepNames(bad); got != nil {
			t.Errorf("ParseStepNames(%q) = %#v, want nil", bad[:min(len(bad), 60)], got)
		}
	}

	raw := `{"v":1,"steps":{"__run_2":"  Run\tunit\u0000tests  ","` + strings.Repeat("k", maxStepID+1) + `":"too long","bad\nid":"drop","long":"` + strings.Repeat("é", 80) + `"},"cut":true}`
	got := ParseStepNames(raw)
	if len(got) != 2 {
		t.Fatalf("got %#v, want 2 entries", got)
	}
	if got["__run_2"] != "Run?unit?tests" {
		t.Errorf("__run_2 = %q", got["__run_2"])
	}
	if len(got["long"]) > MaxStepName || !strings.HasPrefix(got["long"], "éé") {
		t.Errorf("long: len=%d %q", len(got["long"]), got["long"])
	}
}

func TestParseStepNamesCap(t *testing.T) {
	steps := map[string]string{}
	for i := 0; i < MaxStepNames+15; i++ {
		steps[fmt.Sprintf("step_%02d", i)] = fmt.Sprintf("Name %d", i)
	}
	b, err := json.Marshal(map[string]any{"v": 1, "steps": steps})
	if err != nil {
		t.Fatal(err)
	}
	got := ParseStepNames(string(b))
	if len(got) != MaxStepNames {
		t.Fatalf("len=%d, want %d", len(got), MaxStepNames)
	}
	// Sorted deterministically by key: step_00..step_59 kept, step_60 dropped.
	if got["step_00"] != "Name 0" || got["step_59"] != "Name 59" || got["step_60"] != "" {
		t.Errorf("unexpected keys: 00=%q 59=%q 60=%q", got["step_00"], got["step_59"], got["step_60"])
	}
}

func TestParseGuestAndApplyStepNames(t *testing.T) {
	healthJSON := `{"v":1,"steps":[{"step":"__run","name":"spoofed"},{"step":"__run_2"},{"step":"__actions_checkout#6"}]}`
	g := ParseGuest(map[string]string{
		AttrHealth:    healthJSON,
		AttrStepNames: `{"v":1,"steps":{"__run":"Build","__run_2":"Test"}}`,
	})
	// A newer agent names a repeated ID (the post step).
	post := ParseGuest(map[string]string{AttrHealth: healthJSON, AttrStepNames: `{"v":1,"steps":{"__actions_checkout#6":"Post Run actions/checkout@v7"}}`})
	post.Health.ApplyStepNames(post.StepNames)
	if post.Health.Steps[0].Name != "" || post.Health.Steps[2].Name != "Post Run actions/checkout@v7" {
		t.Errorf("a repeated ID: %+v", post.Health.Steps)
	}
	if g.Health == nil {
		t.Fatal("nil health")
	}
	// ParseHealth must strip any guest-supplied name inside jobvm/health.
	if g.Health.Steps[0].Name != "" {
		t.Errorf("ParseHealth kept spoofed name %q", g.Health.Steps[0].Name)
	}
	wantMap := map[string]string{"__run": "Build", "__run_2": "Test"}
	if !maps.Equal(g.StepNames, wantMap) {
		t.Errorf("StepNames = %#v, want %#v", g.StepNames, wantMap)
	}
	g.Health.ApplyStepNames(g.StepNames)
	if g.Health.Steps[0].Name != "Build" || g.Health.Steps[1].Name != "Test" || g.Health.Steps[2].Name != "" {
		t.Errorf("after ApplyStepNames: %+v", g.Health.Steps)
	}
	// Nil health is a no-op.
	var nh *Health
	nh.ApplyStepNames(wantMap)
}
