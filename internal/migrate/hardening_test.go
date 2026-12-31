// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package migrate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalDirAndWriteFilesSkipSymlinks(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.yml")
	if err := os.WriteFile(outside, []byte("name: secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(wfDir, "link.yml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	files, err := (LocalDir{Dir: dir}).Workflows(context.Background())
	if err != nil {
		t.Fatalf("Workflows: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("expected symlink to be skipped, got %d files", len(files))
	}
	err = WriteFiles([]FileResult{{Path: link, Old: []byte("a"), New: []byte("b"), Changes: []Change{{Line: 1}}}})
	if err == nil {
		t.Fatal("expected WriteFiles to refuse symlink target")
	}
	got, _ := os.ReadFile(outside)
	if string(got) != "name: secret\n" {
		t.Fatalf("outside file was modified: %q", got)
	}
}
