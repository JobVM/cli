// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// TestOpenWebhook opens each payload file: the event and the ID come from
// the headers, the payload has the action of the file, and a bad signature
// gives no webhook.
func TestOpenWebhook(t *testing.T) {
	files, err := filepath.Glob("testdata/webhooks/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no payload files: %v", err)
	}
	key := []byte("k")
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		event, _, _ := strings.Cut(filepath.Base(f), ".")
		h := http.Header{}
		h.Set(HeaderEvent, event)
		h.Set(HeaderDelivery, "d-1")
		h.Set(HeaderSignature, sign256(key, body))
		d, err := OpenWebhook(h, body, key)
		if err != nil || d.ID != "d-1" || d.Event != event {
			t.Fatalf("%s: %+v, %v", f, d, err)
		}
		if bad, err := OpenWebhook(h, body, []byte("other")); !errors.Is(err, provider.ErrBadSignature) || bad != nil {
			t.Errorf("%s, bad signature: %v, %v", f, bad, err)
		}
		job, err := Forge{}.ParseWebhook(h, body, key)
		if event != EventWorkflowJob {
			if !errors.Is(err, provider.ErrNotJobEvent) {
				t.Errorf("%s: ParseWebhook gives %v", f, err)
			}
			continue
		}
		ev, derr := d.WorkflowJob()
		if err != nil || derr != nil {
			t.Fatalf("%s: %v, %v", f, err, derr)
		}
		if ev.WorkflowJob.ID == 0 || job.JobID != ev.WorkflowJob.ID || job.Action != ev.Action || job.Repo != ev.Repository.Name {
			t.Errorf("%s: job event %+v, webhook %+v", f, job, ev)
		}
	}
}
