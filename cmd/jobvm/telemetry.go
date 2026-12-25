// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/license"
	jobusage "github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

var telemetryUsage = docsurl.Links(`usage: jobvm telemetry show    --project P [--region R] [--name jobvm] [--json]
       jobvm telemetry history --project P [--region R] [--name jobvm] [--json]
       (home lab: --provider homelab [--env-file /etc/jobvm/jobvm.env])

  show     the setting (on or off), the last and the next send, the values
           of the last summary with plain names, and the exact payload of
           the next daily vendor telemetry send. The counts of
           a day that has not ended still grow until the send.
  history  the last 30 payloads that the controller sent, the newest first.

  Vendor telemetry is one summary each day to license.jobvm.dev with
  counts, VM start times and one random install ID: no names, no logs,
  no IP addresses, no costs. Turn it off with the Terraform variable
  vendor_telemetry = false (home lab: JOBVM_VENDOR_TELEMETRY=false). See
  docs/telemetry.md.
`)

// telemetryCmd is "jobvm telemetry": show and history.
func telemetryCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, telemetryUsage)
		return 2, nil
	}
	sub := args[0]
	if sub != "show" && sub != "history" {
		return 2, fmt.Errorf("unknown telemetry command %q (show, history)", sub)
	}
	fs := flag.NewFlagSet("telemetry "+sub, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, telemetryUsage) }
	var c common
	c.bindInstall(fs)
	asJSON := fs.Bool("json", false, "print JSON, with the times in RFC 3339")
	envFile := fs.String("env-file", "", "homelab: the env file (default /etc/jobvm/jobvm.env)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2, err
	}
	if fs.NArg() != 0 {
		return 2, errors.New("jobvm telemetry takes no arguments")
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
	if sub == "history" {
		return telemetryHistory(ctx, st, env, *asJSON, out)
	}
	return telemetryShow(ctx, st, env, *asJSON, out)
}

func cliIdentity(st provider.StateStore, env string) vendortel.Identity {
	return func(ctx context.Context) (string, string, error) {
		s, err := license.Read(ctx, st, env, license.DefaultVerifier(), time.Now(), "") // only the IDs; no project check
		if err != nil {
			return "", "", err
		}
		lid := ""
		if s.Lease != nil {
			lid = s.Lease.LicenseID
		}
		return s.InstallID, lid, nil
	}
}

// telemetryNext is the JSON of "jobvm telemetry show".
type telemetryNext struct {
	vendortel.View
	Day     string          `json:"next_day,omitempty"` // the day of the next payload
	Payload json.RawMessage `json:"next_payload,omitempty"`
	Error   string          `json:"next_error,omitempty"` // why there is no valid payload yet
}

func telemetryShow(ctx context.Context, st provider.StateStore, env string, asJSON bool, out io.Writer) (int, error) {
	jm := func(ctx context.Context, month string) (int64, error) {
		m, err := jobusage.ReadMonth(ctx, st, env, month)
		return m.Jobs, err
	}
	n, err := vendortel.ShowNext(ctx, st, env, cliIdentity(st, env), jm, time.Now())
	if err != nil {
		return 1, err
	}
	recs, err := vendortel.History(ctx, st, env)
	if err != nil {
		return 1, err
	}
	view := vendortel.NewView(&n.State, recs)
	if asJSON {
		x := telemetryNext{View: view, Day: n.Day, Payload: n.Body}
		if n.Err != nil {
			x.Error = n.Err.Error()
		}
		x.NextSend = n.At
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(x); err != nil || n.Err != nil {
			return 1, err
		}
		return 0, nil
	}
	f := n.State.Facts
	switch {
	case n.State.Facts.Provider == "":
		fmt.Fprintln(out, "vendor telemetry: the controller did not write its state yet (it does at the first janitor tick)")
	case f.On:
		fmt.Fprintln(out, "vendor telemetry: on (Terraform vendor_telemetry = false turns it off)")
	default:
		fmt.Fprintf(out, "vendor telemetry: off (%s); the controller sends nothing\n", f.Off)
	}
	if !n.At.IsZero() {
		fmt.Fprintf(out, "next send: %s (a random time in the UTC day), payload of the day %s\n", vendortel.MinuteText(n.At), n.Day)
	}
	if n.State.LastResult != "" {
		at := ""
		if !n.State.LastSend.IsZero() {
			at = vendortel.MinuteText(n.State.LastSend) + ", "
		}
		fmt.Fprintf(out, "last send: %s%s %s (day %s)\n", at, n.State.LastResult, n.State.LastCode, orNone(n.State.LastDay))
	}
	if len(view.Summary) > 0 {
		fmt.Fprintf(out, "the last summary (day %s) had:\n", view.Last.Day)
		for _, x := range view.Summary {
			fmt.Fprintf(out, "  %s: %s\n", x.Name, x.Value)
		}
	}
	if n.Err != nil {
		fmt.Fprintf(out, "no valid payload yet: %v\n", n.Err)
		return 1, nil
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, n.Body, "", "  "); err != nil {
		return 1, err
	}
	fmt.Fprintln(out, "payload (POST "+vendortel.DefaultURL+" unless vendor_telemetry_url is set):")
	fmt.Fprintln(out, pretty.String())
	fmt.Fprintln(out, schemaLine(n.Payload.Schema()))
	return 0, nil
}

// schemaLine tells the schema version of the payload, and what an older
// server gets (docs/telemetry.md).
func schemaLine(v string) string {
	switch v {
	case "1.3":
		return "schema v1.3 (family_sizes, capacity); a server without v1.3 gets the v1.2 form of the same day"
	case "1.2":
		return "schema v1.2; a server without v1.2 gets the v1.1 form of the same day"
	}
	return "schema v1.1"
}

func telemetryHistory(ctx context.Context, st provider.StateStore, env string, asJSON bool, out io.Writer) (int, error) {
	h, err := vendortel.History(ctx, st, env)
	if err != nil {
		return 1, err
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if h == nil {
			h = []vendortel.Record{}
		}
		return 0, enc.Encode(h)
	}
	if len(h) == 0 {
		fmt.Fprintln(out, "no payload sent yet")
		return 0, nil
	}
	for _, r := range h {
		fmt.Fprintf(out, "#%d %s day %s: %s %s\n%s\n\n", r.Seq, vendortel.MinuteText(r.SentAt), r.Day, r.Result, r.Code, r.Payload)
	}
	return 0, nil
}
