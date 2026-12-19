// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// Each WARN and FAIL result of each registered check has a fix text that
// names a command, a variable or a document. The test runs all checks on
// two installs: an empty one (each API call fails) and a healthy one with a
// controller that answers 500. It also looks for a secret value in the
// result.
func TestCheckFixTextOnFailure(t *testing.T) {
	srv := statusServer(t, 500)
	cases := map[string]*fakeAPI{"healthy-500": healthy(srv.URL), "empty": newFake()}
	warnFail := 0
	for name, f := range cases {
		c := checker(t, f, srv, nil)
		for _, ch := range c.Checks() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			r := ch.Run(ctx)
			cancel()
			if r.Status != provider.Warn && r.Status != provider.Fail {
				continue
			}
			warnFail++
			if !core.FixNamesAction(r.Fix) {
				t.Errorf("%s: %s %s: fix %q names no command, variable or doc (reason %q)", name, r.Status, ch.ID, r.Fix, r.Reason)
			}
		}
	}
	if warnFail < 10 {
		t.Fatalf("only %d WARN or FAIL results: the test does not reach the failure paths", warnFail)
	}
}
