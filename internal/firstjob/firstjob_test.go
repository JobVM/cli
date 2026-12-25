// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package firstjob

import (
	"net/url"
	"strings"
	"testing"
)

func TestURL(t *testing.T) {
	u, err := url.Parse(URL("https://ghe.example.com", "acme", "web.app", "test"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "ghe.example.com" || u.Path != "/acme/web.app/new/HEAD" || u.Query().Get("filename") != File || u.Query().Get("value") != Workflow("test") {
		t.Errorf("%s", u)
	}
	if !strings.Contains(Workflow("test"), "runs-on: jobvm/cpu=2/env=test\n") || !strings.Contains(Workflow("production"), "runs-on: jobvm/cpu=2\n") {
		t.Error("wrong label")
	}
}
