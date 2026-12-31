// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestIter56ControllerInvalidListenDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "jobvm.env")
	if err := os.WriteFile(envPath, []byte("JOBVM_LISTEN=bad host\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Doctor{}
	c := d.newChecker(provider.DoctorOptions{Params: map[string]string{"env-file": envPath}})
	res := c.controller(context.Background())
	if res.Status != provider.Fail {
		t.Fatalf("status = %v, want Fail (reason=%q)", res.Status, res.Reason)
	}
}
