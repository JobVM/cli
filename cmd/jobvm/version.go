// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// versionCmd prints the CLI version. With --project it also prints the
// release version of each part of the install (docs/upgrade.md).
func versionCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	project := false
	asJSON := fs.Bool("json", false, "print JSON")
	if err := parseFlags(fs, args, out, versionUsage); err != nil {
		return 2, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "project" {
			project = true
		}
	})
	if !project {
		if *asJSON {
			return 0, json.NewEncoder(out).Encode(map[string]string{"cli": version})
		}
		fmt.Fprintln(out, versionString())
		return 0, nil
	}
	if err := c.check(); err != nil {
		return 2, err
	}
	api, err := gcpAPI(ctx, c)
	if err != nil {
		return 2, err
	}
	return printVersions(ctx, api, &http.Client{Timeout: 15 * time.Second}, c, *asJSON, out)
}

// noService is the error for an install with no controller service. The
// usual cause of a 404 is a wrong --region or --name: each command has the
// default region us-central1.
func noService(f *gcpdoctor.Facts, c common) error {
	hint := ""
	if noInstall(f) {
		// The text of Google can end with a point.
		sep := "."
		if strings.HasSuffix(f.ServiceErr.Error(), ".") {
			sep = ""
		}
		hint = sep + fmt.Sprintf(" Check --region (now %s) and --name (now %s); main.tf has the values", c.region, c.name)
	}
	return fmt.Errorf("read the Cloud Run service %s: %w%s", f.ServiceName(), f.ServiceErr, hint)
}

// noInstall tells if the region has no install of this name, or if the
// region does not exist: Google answers 404, 400 or 403 for a wrong region.
func noInstall(f *gcpdoctor.Facts) bool {
	return f.Service == nil && (gcpdoctor.IsNotFound(f.ServiceErr) || gcpdoctor.IsNoLocation(f.ServiceErr))
}

func printVersions(ctx context.Context, api gcpdoctor.API, hc *http.Client, c common, asJSON bool, out io.Writer) (int, error) {
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	if f.Service == nil {
		return 2, noService(f, c)
	}
	v := gcpdoctor.ReadVersions(ctx, hc, f)
	mis := v.Mismatch()
	if asJSON {
		doc := map[string]any{"cli": version, "release": v.Release(), "controller": v.Controller,
			"module": v.Module, "cache_bundle": v.CacheBundle, "collector_bundle": v.Otelcol,
			"image": v.Image, "match": len(mis) == 0}
		if v.ControllerErr != "" {
			doc["controller_error"] = v.ControllerErr
		}
		return 0, json.NewEncoder(out).Encode(doc)
	}
	fmt.Fprintln(out, versionString())
	fmt.Fprintf(out, "install %s on %s/%s:\n", c.name, c.project, c.region)
	for _, p := range v.Parts() {
		fmt.Fprintf(out, "  %-17s %s\n", p[0], p[1])
	}
	if v.ControllerErr != "" {
		fmt.Fprintf(out, "  controller: %s\n", v.ControllerErr)
	}
	fmt.Fprintf(out, "  image             %s\n", v.Image)
	if v.Release() == "" || v.Release() == "dev" {
		fmt.Fprintln(out, docsurl.Links("release: unknown (an install before 0.1.0 or a dev build); see docs/upgrade.md"))
		return 1, nil
	}
	if len(mis) > 0 {
		fmt.Fprintf(out, "mismatch: release %s; %v (%s)\n", v.Release(), mis, c.cmd("jobvm doctor --only gcp.versions"))
		return 1, nil
	}
	return 0, nil
}
