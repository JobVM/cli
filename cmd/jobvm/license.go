// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
	hldoctor "github.com/jobvm/cli/providers/homelab/doctor"
)

var licenseUsage = docsurl.Links(`usage: jobvm license status  --project P [--region R] [--name jobvm] [--json]
       jobvm license extend  --project P [--region R] [--name jobvm] CODE
       jobvm license install --project P [--region R] [--name jobvm] FILE
       (home lab: --provider homelab [--env-file /etc/jobvm/jobvm.env])

  status   the license state of the install: valid, expired or none, the
           lease (ID, tier, dates), the install ID and the last refresh.
  extend   store an emergency code (a short signed lease from JobVM by
           email). Its prev must be the current lease_id.
  install  store a lease from a file (an air-gapped install). Its prev must
           be the current lease_id, or empty for a new chain.

  The commands read and write the state of the controller (the state bucket,
  or the state folder of a home lab). The controller reads the new lease
  within 5 minutes. They never print a token. See docs/license.md.
`)

// licenseVerifier checks the leases of the CLI. Tests replace it: a
// normal build accepts no test key (internal/license, keys.go).
var licenseVerifier = license.DefaultVerifier

// licenseEnvTarget returns the env of the controller: JOBVM_LICENSE_ENFORCE
// tells if the runner cap applies, and JOBVM_LICENSE_REFRESH selects the
// steps. ok is false when the settings are not known. Tests replace it.
var licenseEnvTarget = func(ctx context.Context, c common, envFile string) (env map[string]string, ok bool) {
	switch c.provider {
	case "gcp":
		api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
		if err != nil {
			return nil, false
		}
		return gcpdoctor.ControllerEnv(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	case "homelab":
		if envFile == "" {
			envFile = hldoctor.DefaultEnvFile
		}
		env, err := hldoctor.ReadEnvFile(envFile)
		if err != nil {
			return nil, false
		}
		return env, true
	}
	return nil, false
}

// licenseCmd is "jobvm license": status, extend and install.
func licenseCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, licenseUsage)
		return 2, nil
	}
	sub := args[0]
	fs := flag.NewFlagSet("license "+sub, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, licenseUsage) }
	var c common
	c.bindInstall(fs)
	asJSON := fs.Bool("json", false, "print JSON (status)")
	envFile := fs.String("env-file", "", "homelab: the env file (default /etc/jobvm/jobvm.env)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2, err
	}
	var token string
	switch sub {
	case "status":
		if fs.NArg() != 0 {
			return 2, errors.New("license status takes no arguments")
		}
	case "extend":
		if fs.NArg() != 1 {
			return 2, errors.New("usage: jobvm license extend CODE")
		}
		token = fs.Arg(0)
	case "install":
		if fs.NArg() != 1 {
			return 2, errors.New("usage: jobvm license install FILE")
		}
		b, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return 1, err
		}
		token = strings.TrimSpace(string(b))
	default:
		return 2, fmt.Errorf("unknown license command %q (status, extend, install)", sub)
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, env, _, err := usageTarget(ctx, c, *envFile)
	if err != nil {
		return 1, err
	}
	v := licenseVerifier()
	now := time.Now()
	// project_hash: the GCP project, or the install ID on a home lab.
	project := ""
	if c.provider == "gcp" {
		project = c.project
	}
	if sub != "status" {
		mode := license.Chain
		if sub == "install" {
			mode = license.ChainOrNew
		}
		l, err := license.Install(ctx, st, env, v, token, now, mode, project)
		if err != nil {
			return 1, fmt.Errorf("the lease is not stored: %w", err)
		}
		fmt.Fprintf(out, "stored lease %s (prev %s), tier %s, expires %s\n", l.LeaseID, orNone(l.Prev), l.Tier, l.ExpiresAt.UTC().Format(time.RFC3339))
		fmt.Fprintln(out, "The controller reads it within 5 minutes.")
	}
	s, err := license.Read(ctx, st, env, v, now, project)
	if err != nil {
		return 1, err
	}
	refresh := true // the default
	if e, ok := licenseEnvTarget(ctx, c, *envFile); ok {
		s.SetEnforce(e["JOBVM_LICENSE_ENFORCE"])
		if v, err := strconv.ParseBool(e["JOBVM_LICENSE_REFRESH"]); err == nil {
			refresh = v
		}
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(s)
	}
	writeLicense(out, c, s, refresh)
	return 0, nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func writeLicense(out io.Writer, c common, s license.Status, refresh bool) {
	b := s.Brief(refresh, c.provider == "homelab")
	fmt.Fprintf(out, "License: %s\n%s\n", b.Short, b.Effect)
	if len(b.Steps) == 0 {
		fmt.Fprintln(out, "Nothing to do.")
	}
	for i, x := range b.Steps {
		fmt.Fprintf(out, "%d. %s\n", i+1, strings.TrimSpace(x.Text+" "+x.URL))
		if x.Command != "" {
			fmt.Fprintf(out, "     %s\n", c.cmd(x.Command))
		}
	}
	fmt.Fprintln(out, "\nDetails:")
	fmt.Fprintf(out, "jobvm license: %s\n", c.cmd(s.Summary()))
	fmt.Fprintf(out, "install_id: %s\n", orNone(s.InstallID))
	if l := s.Lease; l != nil {
		fmt.Fprintf(out, "lease: %s (prev %s), license %s, tier %s, job limit %d\n", l.LeaseID, orNone(l.Prev), license.MaskID(l.LicenseID), l.Tier, l.JobLimit)
		fmt.Fprintf(out, "issued: %s, expires: %s\n", l.IssuedAt.UTC().Format(time.RFC3339), l.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if !s.LastRefresh.IsZero() {
		fmt.Fprintf(out, "last refresh: %s, error: %s\n", s.LastRefresh.UTC().Format(time.RFC3339), orNone(s.LastError))
	}
	if s.ClockBehind {
		fmt.Fprintln(out, "warning: the clock is behind the newest time that the controller saw")
	}
	if s.Stale {
		fmt.Fprintln(out, "warning: no new lease for 7 days or more; check that the controller can reach the license server")
	}
	if s.Degraded && s.Enforce != nil && !*s.Enforce {
		fmt.Fprintf(out, "Degraded mode is not enforced (license_enforce = false): no runner cap; jobs still run. See %s.\n", docsurl.URL("docs/license.md"))
	} else if s.Degraded {
		fmt.Fprintf(out, "Degraded mode: at most %d runners at the same time; jobs still run. See %s.\n", license.DegradedRunners, docsurl.URL("docs/license.md"))
	}
}
