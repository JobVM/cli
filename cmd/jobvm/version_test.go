// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestPrintVersions(t *testing.T) {
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	f, srv := upgradeFake(t, "0.1.0")
	var out bytes.Buffer
	code, err := printVersions(context.Background(), f, srv.Client(), c, false, &out)
	if err != nil || code != 0 {
		t.Fatalf("exit %d %v:\n%s", code, err, out.String())
	}
	for _, want := range []string{"controller        0.1.0", "cache bundle      0.1.0", "collector bundle  0.1.0"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code, _ := printVersions(context.Background(), f, srv.Client(), c, true, &out); code != 0 || !strings.Contains(out.String(), `"match":true`) {
		t.Errorf("json: exit %d %s", code, out.String())
	}
}
