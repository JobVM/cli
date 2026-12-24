// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// minIaCMinor is N in 1.N, the oldest Terraform and OpenTofu version that
// the module accepts (required_version in terraform/main.tf).
const minIaCMinor = 9

// iacVersionLimit is the time limit of iacVersion. Tests replace it.
var iacVersionLimit = 20 * time.Second

// iacVersion is the version of the Terraform or OpenTofu binary, for
// example "1.9.8". "": not known. Tests replace it.
var iacVersion = func(ctx context.Context, bin string) string {
	ctx, cancel := context.WithTimeout(ctx, iacVersionLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "version", "-json")
	// The binary can be a wrapper script. Its child process keeps the pipe
	// open after the kill of the script. WaitDelay stops the wait for it.
	cmd.WaitDelay = time.Second
	// OpenTofu has the same field name.
	b, err := cmd.Output()
	var v struct {
		Version string `json:"terraform_version"`
	}
	if err != nil || json.Unmarshal(b, &v) != nil {
		return ""
	}
	return v.Version
}

// checkIaCVersion refuses a binary that is too old for the module. Without
// it, jobvm install turns on the APIs and writes main.tf, and then init
// fails. An unknown version is not an error: init checks it again.
func checkIaCVersion(ctx context.Context, bin string) error {
	v := iacVersion(ctx, bin)
	p := strings.SplitN(v, ".", 3)
	if len(p) < 3 {
		return nil
	}
	major, err1 := strconv.Atoi(p[0])
	minor, err2 := strconv.Atoi(p[1])
	if err1 != nil || err2 != nil || major > 1 || major == 1 && minor >= minIaCMinor {
		return nil
	}
	name, url := "Terraform", "https://developer.hashicorp.com/terraform/install"
	if bin == "tofu" {
		name, url = "OpenTofu", "https://opentofu.org/docs/intro/install/"
	}
	return fmt.Errorf("%s on PATH is %s %s, and the module needs %s 1.%d or later. Fix: install a newer version (%s), then run jobvm install again. No change was made", bin, name, v, name, minIaCMinor, url)
}
