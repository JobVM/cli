// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm uninstall --dry-run": the resources that terraform destroy does
// not delete (docs/uninstall.md). It only reads. It lists the VMs, disks
// and snapshots that the controller made for the install (label
// jobvm-install, or no such label for the default install), the images
// with the label of the install, the controller image repository, the
// token secret, and the steps that need a person. It prints the delete
// commands and runs none of them. A delete command fails closed: when
// the tool cannot prove that only this install uses a resource, the line
// says "keep it" and why, with no command.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

var uninstallUsage = docsurl.Links(`usage: jobvm uninstall --dry-run --project P [--region R] --name NAME [--image-repo jobvm]

  Lists what stays after terraform destroy, with the delete commands. It
  only reads; it deletes nothing. --name is the Terraform name variable
  of the install; it is required when the project has more than one
  install. A resource that another install or service can use gets
  "keep it" and no command. Run it before and after the destroy:
  after the destroy, each listed resource is a leftover. The full steps:
  docs/uninstall.md.

`)

// uninstallAPI makes the API client. Tests replace it.
var uninstallAPI = func(ctx context.Context, project string) (gcpdoctor.API, error) {
	return gcpdoctor.NewHTTPAPI(ctx, project)
}

// terraformKinds are the values of the label jobvm on resources that
// Terraform makes. terraform destroy deletes them, so they are no
// leftover.
var terraformKinds = map[string]bool{
	"controller": true, "nat": true, "proxy": true, "listener": true, "insights": true,
	"events": true, "docker-cache": true, "registry-mirror": true, "serverless": true,
}

// leftover is one resource that the controller made.
type leftover struct {
	Kind, Name, Zone, Status string
}

func (l leftover) where() string {
	if l.Zone == "" {
		return "global"
	}
	return l.Zone
}

func (l leftover) deleteCmd(project string) string {
	z := ""
	if l.Zone != "" {
		z = " --zone " + l.Zone
	}
	return fmt.Sprintf("gcloud compute %s delete %s%s --project %s --quiet", l.Kind+"s", l.Name, z, project)
}

type gceItem struct {
	Name   string            `json:"name"`
	Zone   string            `json:"zone"`
	Status string            `json:"status"`
	Labels map[string]string `json:"labels"`
}

func uninstallCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(out)
	var c common
	c.bindInstall(fs)
	dry := fs.Bool("dry-run", false, "list the leftovers and the delete commands; delete nothing (the only mode)")
	repo := fs.String("image-repo", "jobvm", docsurl.Links("the Artifact Registry repository of the controller image (docs/ai/gcp.md, step 3)"))
	fs.Usage = func() { fmt.Fprint(out, uninstallUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	nameSet := false
	fs.Visit(func(f *flag.Flag) { nameSet = nameSet || f.Name == "name" })
	if !*dry {
		return 2, errors.New(docsurl.Links("uninstall: only --dry-run exists; it lists the leftovers. Follow docs/uninstall.md for the removal"))
	}
	if c.provider != "gcp" {
		return 2, fmt.Errorf("uninstall: provider %q: only gcp; for a home lab see %s", c.provider, docsurl.URL("docs/uninstall.md"))
	}
	if err := c.check(); err != nil {
		return 2, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	api, err := uninstallAPI(ctx, c.project)
	if err != nil {
		return 2, err
	}
	id := provider.InstallID(c.name)

	// Each read first; the output comes after the check of --name.
	base := "https://compute.googleapis.com/compute/v1/projects/" + c.project + "/"
	var found, builds []leftover
	var notes []string
	unlabeledImages := 0
	installs := map[string]bool{}
	for _, q := range []struct{ kind, url, filter string }{
		{"instance", base + "aggregated/instances", "labels.jobvm:*"},
		{"disk", base + "aggregated/disks", "labels.jobvm:*"},
		{"image", base + "global/images", "labels.jobvm:*"},
		{"snapshot", base + "global/snapshots", "labels.jobvm-sticky:*"},
	} {
		items, note, err := listGCE(ctx, api, q.url, q.filter)
		if err != nil {
			notes = append(notes, q.kind+"s: "+err.Error())
			continue
		}
		if note != "" {
			notes = append(notes, q.kind+"s: "+note)
		}
		for _, it := range items {
			l := leftover{Kind: q.kind, Name: it.Name, Zone: path.Base(it.Zone), Status: it.Status}
			if l.Zone == "." || l.Zone == "/" {
				l.Zone = ""
			}
			kind := it.Labels["jobvm"]
			switch {
			case kind == "packer-build":
				// A VM or disk of an image build (images/*.pkr.hcl). It is
				// of no install; Packer deletes it at the end of the build.
				builds = append(builds, l)
				continue
			case terraformKinds[kind]:
				continue
			}
			if v := it.Labels[provider.LabelInstall]; v != "" {
				installs[v] = true
			}
			if q.kind == "image" {
				// A runner image of a build has the label jobvm=runner and
				// no jobvm-install label. Each install of the project can
				// use it (image_x64 = .../family/...). Only an image with
				// the label of this install is a leftover of this install.
				if it.Labels[provider.LabelInstall] != id {
					if it.Labels[provider.LabelInstall] == "" {
						unlabeledImages++
					}
					continue
				}
			} else if provider.InstallOf(it.Labels) != id {
				continue
			}
			found = append(found, l)
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Kind < found[j].Kind })

	// The Cloud Run services and jobs of all regions: another install, its
	// serverless runners or a service of the user can use the image
	// repository or the token secret of this install (read-only).
	svcs, closed, svcErr := gcpdoctor.ListAllServices(ctx, api, c.project)
	if svcErr == nil {
		for _, v := range gcpdoctor.Installs(svcs) {
			installs[v] = true
		}
	}
	var others []string
	for v := range installs {
		if v != id {
			others = append(others, v)
		}
	}
	sort.Strings(others)
	if !nameSet && len(others) > 0 {
		all := append([]string{id}, others...)
		sort.Strings(all)
		return 2, fmt.Errorf("uninstall: the project %s has more than one install (%s); give --name NAME (the Terraform name variable) of the install to remove", c.project, strings.Join(all, ", "))
	}

	fmt.Fprintf(out, "jobvm uninstall --dry-run: install %s in project %s (read-only; nothing changes)\n", id, c.project)
	if len(others) > 0 {
		fmt.Fprintf(out, "Other installs in the project: %s. Nothing below is of them.\n", strings.Join(others, ", "))
	}

	fmt.Fprintf(out, "\nInstall %s: made by the controller (terraform destroy does not delete them):\n", id)
	if len(found) == 0 && len(notes) == 0 {
		fmt.Fprintln(out, "  none")
	}
	for _, l := range found {
		fmt.Fprintf(out, "  %-8s %s (%s, %s)\n", l.Kind, l.Name, l.where(), l.Status)
	}
	for _, n := range notes {
		fmt.Fprintf(out, "  not read: %s\n", n)
	}
	if len(found) > 0 {
		fmt.Fprintln(out, "  Delete them after terraform destroy (the controller can start a new VM before):")
		for _, l := range found {
			fmt.Fprintln(out, "    "+l.deleteCmd(c.project))
		}
	}
	if unlabeledImages > 0 {
		fmt.Fprintf(out, "  not listed: %d images with the label jobvm and no jobvm-install label (runner images of an image build; each install of the project can use them)\n", unlabeledImages)
	}
	for _, b := range builds {
		fmt.Fprintf(out, "  build %s %s (%s, %s): an image build, not of this install; no command\n", b.Kind, b.Name, b.where(), b.Status)
	}

	fmt.Fprintf(out, "\nInstall %s: made by hand at install time:\n", id)
	if svcErr == nil && len(closed) > 0 {
		fmt.Fprintf(out, "  note: the project cannot use %d Cloud Run regions (no service there): %s\n", len(closed), strings.Join(closed, " "))
	}
	repoLine(ctx, out, api, c, *repo, id, svcs, svcErr)
	tokenSecretLine(ctx, out, api, c, id, svcs, svcErr)

	fmt.Fprintln(out, "\nNot in the project (a person does these steps):")
	fmt.Fprintln(out, "  the GitHub App: uninstall it from the owner, then delete it in the App settings (Advanced, Delete GitHub App)")
	fmt.Fprintln(out, "  token mode: remove the repository webhook")
	fmt.Fprintln(out, docsurl.Links("\nThe order, the data that terraform destroy deletes (buckets with force_destroy), and what stays (APIs, quota preferences, BigQuery datasets with tables): docs/uninstall.md"))
	return 0, nil
}

// keepLine is the text of a resource that other services use. It has no
// delete command.
func keepLine(users []string) string {
	return "keep it; used by " + strings.Join(users, ", ")
}

// notReadLine is the text of a resource when the Cloud Run services and
// jobs of the project were not read: the tool cannot prove that only
// this install uses it, so it prints no delete command.
func notReadLine(svcErr error) string {
	return "keep it until a read of the Cloud Run services and jobs of the project succeeds (" + core.Trunc(svcErr.Error(), 120) + "); run the dry run again"
}

// repoLine prints the line of the controller image repository. It has a
// delete command only when the repository exists or was not read, and
// no other Cloud Run service or job of the project uses it.
func repoLine(ctx context.Context, out io.Writer, api gcpdoctor.API, c common, repo, id string, svcs []gcpdoctor.ProjectService, svcErr error) {
	ru := "https://artifactregistry.googleapis.com/v1/projects/" + c.project + "/locations/" + c.region + "/repositories/" + url.PathEscape(repo)
	var r struct {
		Name string `json:"name"`
	}
	err := api.Get(ctx, ru, &r)
	head := fmt.Sprintf("  the image repository %s (%s): ", repo, c.region)
	if is404(err) {
		fmt.Fprintln(out, head+"not found")
		return
	}
	if svcErr != nil {
		fmt.Fprintln(out, head+notReadLine(svcErr))
		return
	}
	if users := gcpdoctor.ImageRepoUsers(svcs, c.project, c.region, repo, id); len(users) > 0 {
		fmt.Fprintln(out, head+keepLine(users))
		return
	}
	del := fmt.Sprintf("gcloud artifacts repositories delete %s --location %s --project %s", repo, c.region, c.project)
	if err != nil {
		fmt.Fprintf(out, "%snot read (%s); no Cloud Run service or job of the project uses it; if it exists: %s\n", head, core.Trunc(err.Error(), 120), del)
		return
	}
	fmt.Fprintln(out, head+del)
}

// tokenSecretLine prints the line of the token secret (token mode only).
// The name comes from GITHUB_TOKEN of the controller of the install
// (jobvm init --token-secret can give another name). When the controller
// does not exist (after terraform destroy) or was not read, the line
// uses the default name NAME-github-token, if that secret exists. The
// read gets the metadata of a secret, never its value. A secret that
// another Cloud Run service or job reads gets "keep it", and a secret
// whose users were not read too.
func tokenSecretLine(ctx context.Context, out io.Writer, api gcpdoctor.API, c common, id string, svcs []gcpdoctor.ProjectService, svcErr error) {
	name, found := "", false
	if svcErr == nil {
		name, found = gcpdoctor.TokenSecret(svcs, c.region, id)
	}
	if found && name == "" {
		return // App mode: the controller has no token
	}
	var readErr error
	if !found {
		name = c.name + "-github-token"
		var sec struct {
			Name string `json:"name"`
		}
		readErr = api.Get(ctx, "https://secretmanager.googleapis.com/v1/projects/"+c.project+"/secrets/"+url.PathEscape(name), &sec)
		if is404(readErr) {
			return // App mode, or no secret with the default name
		}
	}
	head := fmt.Sprintf("  the token secret %s (token mode): ", name)
	if svcErr != nil {
		fmt.Fprintln(out, head+notReadLine(svcErr))
		return
	}
	if users := gcpdoctor.SecretUsers(svcs, c.region, name, id); len(users) > 0 {
		fmt.Fprintln(out, head+keepLine(users))
		return
	}
	del := fmt.Sprintf("gcloud secrets delete %s --project %s", name, c.project)
	if readErr != nil {
		fmt.Fprintf(out, "%snot read (%s); no Cloud Run service or job of the project uses it; if it exists: %s\n", head, core.Trunc(readErr.Error(), 120), del)
		return
	}
	fmt.Fprintln(out, head+del)
}

// listGCE reads a Compute Engine list (global or aggregated) with a
// filter, at most 20 pages. note names what the list did not read: the
// unreachable zones of an aggregated list, or the pages after the 20th.
func listGCE(ctx context.Context, api gcpdoctor.API, u, filter string) (items []gceItem, note string, err error) {
	var all []gceItem
	var unreachable []string
	tok := ""
	for range 20 {
		var page struct {
			Items        json.RawMessage `json:"items"`
			Next         string          `json:"nextPageToken"`
			Unreachables []string        `json:"unreachables"`
		}
		q := u + "?maxResults=500&filter=" + url.QueryEscape(filter)
		if strings.Contains(u, "/aggregated/") {
			q += "&returnPartialSuccess=true"
		}
		if tok != "" {
			q += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, q, &page); err != nil {
			return nil, "", err
		}
		items, err := gceItems(page.Items)
		if err != nil {
			return nil, "", err
		}
		all = append(all, items...)
		unreachable = append(unreachable, page.Unreachables...)
		if tok = page.Next; tok == "" {
			break
		}
	}
	var n []string
	if len(unreachable) > 0 {
		n = append(n, "the zones "+strings.Join(unreachable, " ")+" did not answer; run the dry run again")
	}
	if tok != "" {
		n = append(n, "more than 20 pages; the list is not complete")
	}
	return all, strings.Join(n, "; "), nil
}

// gceItems reads the items of a list: a JSON list (global), or a map of
// scopes, each with one list ("instances", "disks") and maybe a warning
// (aggregated).
func gceItems(raw json.RawMessage) ([]gceItem, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil, nil
	}
	var out []gceItem
	if strings.HasPrefix(s, "[") {
		err := json.Unmarshal(raw, &out)
		return out, err
	}
	var scopes map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &scopes); err != nil {
		return nil, err
	}
	for _, sc := range scopes {
		for k, v := range sc {
			if k == "warning" {
				continue
			}
			var l []gceItem
			if err := json.Unmarshal(v, &l); err != nil {
				return nil, err
			}
			out = append(out, l...)
		}
	}
	return out, nil
}

func is404(err error) bool {
	var he *gcpdoctor.HTTPError
	return errors.As(err, &he) && he.Code == 404
}
