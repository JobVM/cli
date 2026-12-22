// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"math/rand"
	"testing"

	"github.com/jobvm/cli/internal/scrub/scrubtest"
)

// The cause and the next step of a job print text of a user.
func TestWhyLabelTokens(t *testing.T) {
	for _, tok := range scrubtest.Tokens(rand.New(rand.NewSource(5))) {
		for _, sep := range scrubtest.Separators {
			if out := WhyLabel("jobvm" + sep + tok.Text).Reason; tok.Kept(out) {
				t.Errorf("%s after %q: %q", tok.Name, sep, out)
			}
		}
	}
}
