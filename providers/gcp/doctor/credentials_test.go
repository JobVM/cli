// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/scrub"
)

// TestNoCredentialsMessage: each command that finds no login names the
// fix, and the secret scrub keeps the text. Until 1.2.1 only jobvm install
// named the fix, and its JSON had [REDACTED] in place of "ADC:".
func TestNoCredentialsMessage(t *testing.T) {
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("CLOUDSDK_CONFIG", d)
	t.Setenv("PATH", d)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", d+"/none.json")
	_, err := NewHTTPAPI(context.Background(), "acme-ci-123")
	if err == nil || !strings.HasSuffix(err.Error(), "Fix: gcloud auth application-default login") {
		t.Fatalf("err %v", err)
	}
	for _, msg := range []string{err.Error(), "cannot call the Google APIs: " + err.Error()} {
		if got := scrub.Text(msg); got != msg {
			t.Errorf("the scrub changed the text:\n%s\n%s", msg, got)
		}
	}
}
