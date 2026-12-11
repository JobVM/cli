// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The remote Terraform state of "jobvm init": --state-bucket writes a gcs
// backend in main.tf, and --create-state-bucket creates the bucket. The
// state holds the setup token and other secrets, so a production install
// keeps it in a private bucket with versioning (docs/cli.md).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// reBucket is a GCS bucket name without dots: 3 to 63 characters, lower
// case letters, digits, - and _, a letter or a digit first and last.
var reBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,61}[a-z0-9]$`)

// checkStateBucket checks --state-bucket and --create-state-bucket.
func (o *initOpts) checkStateBucket() error {
	o.StateBucket = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(o.StateBucket), "gs://"), "/")
	if o.StateBucket == "" {
		if o.CreateStateBucket {
			return errors.New("--create-state-bucket needs --state-bucket NAME")
		}
		if o.StateProject != "" {
			return errors.New("--state-project needs --state-bucket NAME")
		}
		return nil
	}
	if o.StateProject != "" && !reProject.MatchString(o.StateProject) {
		return fmt.Errorf("--state-project %q: want a Google Cloud project ID", o.StateProject)
	}
	if !reBucket.MatchString(o.StateBucket) || strings.HasPrefix(o.StateBucket, "goog") || strings.Contains(o.StateBucket, "google") {
		return fmt.Errorf("--state-bucket %q: want a GCS bucket name: 3 to 63 lower case letters, digits, - and _, a letter or a digit first and last, no \"goog\" prefix", o.StateBucket)
	}
	if o.CreateStateBucket && o.NoDoctor {
		return errors.New("--create-state-bucket calls the Cloud Storage API; do not use it with --no-doctor")
	}
	return nil
}

// statePrefix is the state prefix of the install in the bucket. One
// bucket can so hold the state of many installs and projects.
func (o *initOpts) statePrefix() string {
	return "jobvm/" + o.Project + "/" + o.Name
}

// stateBucketMeta is the part of a bucket resource that jobvm checks.
type stateBucketMeta struct {
	ProjectNumber string `json:"projectNumber"`
	Versioning    struct {
		Enabled bool `json:"enabled"`
	} `json:"versioning"`
	IAMConfiguration struct {
		UniformBucketLevelAccess struct {
			Enabled bool `json:"enabled"`
		} `json:"uniformBucketLevelAccess"`
		PublicAccessPrevention string `json:"publicAccessPrevention"`
	} `json:"iamConfiguration"`
}

// stateProject is the project that must own the state bucket:
// --state-project, else the install project.
func (o *initOpts) stateProject() string {
	if o.StateProject != "" {
		return o.StateProject
	}
	return o.Project
}

// checkStateOwner refuses an existing state bucket that is not in the
// state project, or that does not have uniform access and enforced public
// access prevention. Versioning off gives a warning only. A name is
// global: another person can create a bucket with an easy name first and
// then read the state (F-05 of docs/research/security-review-2026-11-27.md).
func (o *initOpts) checkStateOwner(ctx context.Context, api gcpdoctor.API, b stateBucketMeta, out io.Writer) error {
	proj := o.stateProject()
	var p struct {
		Number string `json:"projectNumber"`
	}
	if err := api.Get(ctx, "https://cloudresourcemanager.googleapis.com/v1/projects/"+url.PathEscape(proj), &p); err != nil || p.Number == "" {
		msg := "no project number"
		if err != nil {
			msg = core.Trunc(err.Error(), 120)
		}
		return fmt.Errorf("--state-bucket: cannot check the owner of gs://%s: cannot read the project %s (%s)", o.StateBucket, proj, msg)
	}
	if b.ProjectNumber != p.Number {
		return fmt.Errorf("--state-bucket: gs://%s is not in the project %s (the bucket is in the project number %s). The state holds the setup token and the webhook secret, so jobvm refuses a bucket of another project. Use a bucket of %s (--create-state-bucket with a new name), or name the project of the bucket with --state-project",
			o.StateBucket, proj, b.ProjectNumber, proj)
	}
	fix := "gcloud storage buckets update gs://" + o.StateBucket + " --uniform-bucket-level-access --public-access-prevention"
	if !b.IAMConfiguration.UniformBucketLevelAccess.Enabled {
		return fmt.Errorf("--state-bucket: gs://%s does not have uniform bucket-level access, so object ACLs can open the state. Fix: %s", o.StateBucket, fix)
	}
	if b.IAMConfiguration.PublicAccessPrevention != "enforced" {
		return fmt.Errorf("--state-bucket: gs://%s does not have public access prevention enforced (it is %q). Fix: %s", o.StateBucket, b.IAMConfiguration.PublicAccessPrevention, fix)
	}
	if !b.Versioning.Enabled {
		fmt.Fprintf(out, "state bucket: WARN: versioning is off on gs://%s; a bad write can lose the state. Fix: gcloud storage buckets update gs://%s --versioning\n", o.StateBucket, o.StateBucket)
	}
	return nil
}

// stateBucketCreateCmd is the gcloud command that creates the bucket.
func (o *initOpts) stateBucketCreateCmd() string {
	return fmt.Sprintf("gcloud storage buckets create gs://%s --project=%s --location=%s --uniform-bucket-level-access --public-access-prevention && gcloud storage buckets update gs://%s --versioning",
		o.StateBucket, o.stateProject(), o.Region, o.StateBucket)
}

// stateBucket checks that the state bucket exists and is safe
// (checkStateOwner). With --create-state-bucket it creates a missing
// bucket: with --yes at once, in a terminal after a yes. A bucket that
// the CLI cannot read is an error: the CLI cannot check its owner.
func (o *initOpts) stateBucket(ctx context.Context, api gcpdoctor.API, out io.Writer) error {
	if o.StateBucket == "" {
		return nil
	}
	var b stateBucketMeta
	err := api.Get(ctx, "https://storage.googleapis.com/storage/v1/b/"+url.PathEscape(o.StateBucket)+"?fields=name,projectNumber,versioning,iamConfiguration", &b)
	switch {
	case err == nil:
		if err := o.checkStateOwner(ctx, api, b, out); err != nil {
			return err
		}
		o.stateOK = true
		fmt.Fprintf(out, "state bucket: gs://%s exists (in %s, uniform access, public access prevention enforced)\n", o.StateBucket, o.stateProject())
		return nil
	case !gcpdoctor.IsNotFound(err):
		// The state holds the setup token and the webhook secret. A
		// bucket that the CLI cannot read can belong to another person
		// (F-05 of docs/research/security-review-2026-11-27.md).
		return fmt.Errorf("--state-bucket: cannot check gs://%s (%s). The state holds secrets, so jobvm uses only a bucket that it can check: the account needs storage.buckets.get on the bucket (for example roles/storage.admin). Fix the access, or use another bucket name with --create-state-bucket",
			o.StateBucket, core.Trunc(err.Error(), 120))
	}
	if !o.CreateStateBucket {
		fmt.Fprintf(out, "state bucket: gs://%s does not exist. Fix: run jobvm init again with --create-state-bucket, or: %s\n", o.StateBucket, o.stateBucketCreateCmd())
		return nil
	}
	if !o.Yes {
		fmt.Fprintf(out, "Create the bucket gs://%s in %s (location %s, versioning on, no public access)? [y/N]: ", o.StateBucket, o.stateProject(), o.Region)
		var line string
		if o.in != nil {
			line, _ = o.in.ReadString('\n')
		}
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintf(out, "state bucket: not created. Create it before terraform init: %s\n", o.stateBucketCreateCmd())
			return nil
		}
	}
	body := map[string]any{
		"name":       o.StateBucket,
		"location":   o.Region,
		"versioning": map[string]any{"enabled": true},
		"iamConfiguration": map[string]any{
			"uniformBucketLevelAccess": map[string]any{"enabled": true},
			"publicAccessPrevention":   "enforced",
		},
		"labels": map[string]any{"jobvm": "state"},
	}
	if err := api.Post(ctx, "https://storage.googleapis.com/storage/v1/b?project="+url.QueryEscape(o.stateProject()), body, &struct{}{}); err != nil {
		return fmt.Errorf("--create-state-bucket: cannot create gs://%s: %s. Fix: %s", o.StateBucket, core.Trunc(err.Error(), 160), o.stateBucketCreateCmd())
	}
	o.stateOK = true
	fmt.Fprintf(out, "state bucket: created gs://%s (versioning on, no public access)\n", o.StateBucket)
	return nil
}
