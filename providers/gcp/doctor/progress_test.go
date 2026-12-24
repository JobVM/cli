// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/internal/progress"
)

// slowLogs answers entries:list after 3 s: two pages, 1000 and 400 lines.
type slowLogs struct{ API }

func (slowLogs) Post(_ context.Context, _ string, in, out any) error {
	time.Sleep(3 * time.Second)
	n, next := 1000, "2"
	if in.(map[string]any)["pageToken"] != nil {
		n, next = 400, ""
	}
	b, _ := json.Marshal(map[string]any{"entries": make([]map[string]any, n), "nextPageToken": next})
	return json.Unmarshal(b, out)
}

// The progress line of a log read has the count of the lines so far.
func TestProgressOfLogRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b bytes.Buffer
		l := progress.Start(&b, func() int { return 80 })
		ctx := progress.With(context.Background(), l)
		if _, err := ReadEvents(ctx, slowLogs{}, Origin{}, "p", "jobvm", time.Now(), "", 5000); err != nil {
			t.Fatal(err)
		}
		l.Stop()
		for _, want := range []string{"jobvm: reads job events (2 s)", "jobvm: reads job events, 1,000 so far (5 s)"} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("no %q in %q", want, b.String())
			}
		}
	})
}

// A slow gcloud gives one note with the faster way: Application Default
// Credentials. A fast gcloud gives no note.
func TestSlowGcloudNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b bytes.Buffer
		l := progress.Start(&b, func() int { return 80 })
		ctx := progress.With(context.Background(), l)
		noteSlowGcloud(ctx, 1500*time.Millisecond)
		if b.Len() != 0 {
			t.Errorf("fast gcloud: %q", b.String())
		}
		noteSlowGcloud(ctx, 4200*time.Millisecond)
		noteSlowGcloud(ctx, 5*time.Second)
		l.Stop()
		if s := b.String(); s != "Note: gcloud took 4 s to give a token. Faster: gcloud auth application-default login\n" {
			t.Errorf("note %q", s)
		}
	})
}
