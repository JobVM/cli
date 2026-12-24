// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The commands in the alert texts of Terraform: each command and each flag
// exists. -h stops the command after its flags, so nothing connects.
func TestAlertCommands(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile(moduleDir + "/alert_texts.tf")
	if err != nil {
		t.Fatal(err)
	}
	cmds := regexp.MustCompile(`cmd = "([^"]+)"`).FindAllStringSubmatch(string(b), -1)
	if len(cmds) < 19 {
		t.Fatalf("%d commands", len(cmds))
	}
	try := func(cmd string) (int, error) {
		// With -h, license and spend accept each second word. Their usage
		// has the correct words.
		f := strings.Fields(cmd)
		if u := map[string]string{"license": licenseUsage, "spend": spendUsage}[f[0]]; u != "" && !regexp.MustCompile(`\bjobvm `+f[0]+` (\w+\|)*`+f[1]+`\b`).MatchString(u) {
			return 2, fmt.Errorf("no command %s %s", f[0], f[1])
		}
		var out bytes.Buffer
		return run(context.Background(), append(f, "--project", "p1", "--region", "r1", "--name", "n1", "-h"), &out)
	}
	for _, m := range cmds {
		if code, err := try(m[1]); code != 0 || err != nil {
			t.Errorf("jobvm %s: %d, %v", m[1], code, err)
		}
	}
	for _, bad := range []string{"quota plam", "event --list 20", "events --lisst 20", "license stat", "spend stat"} {
		if code, err := try(bad); code == 0 && err == nil {
			t.Errorf("jobvm %s passes", bad)
		}
	}
}
