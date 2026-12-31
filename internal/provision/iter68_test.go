// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provision

import (
	"context"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestIter68AddFailureResetsOnCorruptJSON(t *testing.T) {
	st := &provider.MemState{}
	ctx := context.Background()
	if err := st.Put(ctx, FailuresKey("prod"), []byte(`[{"job_id":99,"repo":"a/b"},{bad`), ""); err != nil {
		t.Fatal(err)
	}
	if err := AddFailure(ctx, st, "prod", Failure{JobID: 1, Repo: "c/d", At: time.Now(), Reason: "error"}); err != nil {
		t.Fatal(err)
	}
	fs, err := ReadFailures(ctx, st, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].JobID != 1 {
		t.Fatalf("failures = %+v, want only job 1 after corrupt JSON reset", fs)
	}
}
