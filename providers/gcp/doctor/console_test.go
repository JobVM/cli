// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestConsoleAccess(t *testing.T) {
	ctx := context.Background()
	o := provider.DoctorOptions{Name: "jobvm", Project: proj, Region: reg}
	// No console token in the service: the console is off.
	f := healthy("https://ctl.example.run.app")
	if _, _, err := ConsoleAccess(ctx, f, o); !errors.Is(err, ErrConsoleOff) {
		t.Fatalf("console off: %v", err)
	}
	f = healthy("https://ctl.example.run.app/", map[string]any{"name": "JOBVM_CONSOLE_TOKEN",
		"valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "jobvm-console-token", "version": "latest"}}})
	if _, _, err := ConsoleAccess(ctx, f, o); err == nil {
		t.Fatal("no secret version: no error")
	}
	f.set("GET", secretsAPI+"projects/p1/secrets/jobvm-console-token/versions/latest:access",
		map[string]any{"payload": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("tok\n"))}})
	u, tok, err := ConsoleAccess(ctx, f, o)
	if err != nil || u != "https://ctl.example.run.app" || tok != "tok" {
		t.Fatalf("url %q token set %v err %v", u, tok == "tok", err)
	}
	// No service: the error names it.
	if _, _, err := ConsoleAccess(ctx, newFake(), o); err == nil {
		t.Fatal("no service: no error")
	}
	// IAP-only console: tells the operator about IAP and enable_console.
	fIAP := healthy("https://ctl.example.run.app", map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": "https://console.example.run.app"})
	if _, _, err := ConsoleAccess(ctx, fIAP, o); err == nil || errors.Is(err, ErrConsoleOff) {
		t.Fatalf("IAP-only console: %v", err)
	}
}
