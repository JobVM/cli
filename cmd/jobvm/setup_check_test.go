// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
)

// A check item (the CLI cannot read the secret state) does not keep the
// CLI waiting until --wait ends (security review 2026-11-28, finding 11).
func TestSetupGitLabCheckDoesNotWait(t *testing.T) {
	_, _, gl, calls := setupInstall(t)
	// First make the runner, so that the plan item is not create.
	var out bytes.Buffer
	o := setupOptions{Tags: []string{"jobvm/cpu=4"}, Yes: true, Poll: time.Millisecond, Wait: time.Second}
	if code, err := setupGitLab(context.Background(), gl, o, &out); code != 0 || err != nil {
		t.Fatalf("first run: %d %v\n%s", code, err, out.String())
	}
	gl.TokenSecretHasValue = func(context.Context, string) (bool, error) {
		return false, errors.New("403 permission denied")
	}
	out.Reset()
	o.Wait = time.Minute
	start := time.Now()
	code, err := setupGitLab(context.Background(), gl, o, &out)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "cannot confirm 1 runners") {
		t.Fatalf("check item: %d %v\n%s", code, err, out.String())
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the CLI waited %s for a check item", d)
	}
	if *calls != 2 {
		t.Errorf("%d setup tasks, want 2 (the controller checks the item)", *calls)
	}
	if s := out.String(); !strings.Contains(s, "check") || !strings.Contains(s, "403 permission denied") {
		t.Errorf("the plan has no check item with its note:\n%s", s)
	}
}

// A token secret with no value (its version write failed) is not ok: the
// plan resets the token (finding 11).
func TestSetupGitLabSecretWithNoValue(t *testing.T) {
	_, sec, gl, _ := setupInstall(t)
	var out bytes.Buffer
	o := setupOptions{Tags: []string{"jobvm/cpu=4"}, Yes: true, Poll: time.Millisecond, Wait: time.Second}
	if code, err := setupGitLab(context.Background(), gl, o, &out); code != 0 || err != nil {
		t.Fatalf("first run: %d %v\n%s", code, err, out.String())
	}
	// Replace the secret with an empty one.
	key := gitlab.StoreKey(gitlab.RunnerName("jobvm", "jobvm/cpu=4"), gitlab.GroupRunner, "acme")
	id := gitlab.TokenSecretID(gl.TokenSecretPrefix, key)
	if err := sec.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := sec.Create(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	o.Yes = false
	if code, err := setupGitLab(context.Background(), gl, o, &out); code != 0 || err != nil {
		t.Fatalf("plan: %d %v", code, err)
	}
	if s := out.String(); !strings.Contains(s, "reset   jobvm/cpu=4") {
		t.Errorf("an empty secret is not reset:\n%s", s)
	}
}
