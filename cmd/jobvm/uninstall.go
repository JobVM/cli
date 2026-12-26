// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// "jobvm uninstall --dry-run": the steps that remove one install
// (docs/uninstall.md). It only reads. It prints only the steps that this
// install needs, with the data that terraform destroy deletes, and with the
// resources that the destroy does not delete: the VMs, disks and snapshots
// that the controller made (label jobvm-install, or no such label for the
// default install), the images with the label of the install, the controller
// image repository and the token secret. It prints the delete commands and
// runs none of them. A delete command fails closed: when the tool cannot
// prove that only this install uses a resource, the line says "keep it" and
// why, with no command.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

var uninstallUsage = docsurl.Links(`usage: jobvm uninstall --dry-run --project P [--region R] --name NAME [--json]

  Prints the steps that remove one install: only the steps that this
  install needs, in their order, with the commands. It names the data that
  terraform destroy deletes. It only reads; it deletes nothing. --name is
  the Terraform name variable of the install; it is required when the
  project has more than one install. A resource that another install or
  service can use gets "keep it" and no command. Run it again after the
  destroy: then it prints the steps that are left. The page:
  docs/uninstall.md.

Examples:
  jobvm uninstall --dry-run --dir jobvm-install
  jobvm uninstall --dry-run --project P --region R --name NAME --json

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
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Zone   string `json:"zone,omitempty"` // "": global
	Status string `json:"status,omitempty"`
}

func (l leftover) where() string {
	if l.Zone == "" {
		return "global"
	}
	return l.Zone
}

// deleteBatch is the most names in one delete command: a line that a
// terminal and a shell can hold.
const deleteBatch = 50

// deleteCmds are the delete commands of the resources: one command for all
// resources of a kind in a zone.
func deleteCmds(ls []leftover, project string) []string {
	var out []string
	for len(ls) > 0 {
		n := 1
		for n < len(ls) && n < deleteBatch && ls[n].Kind == ls[0].Kind && ls[n].Zone == ls[0].Zone {
			n++
		}
		c := "gcloud compute " + ls[0].Kind + "s delete"
		for _, l := range ls[:n] {
			c += " " + core.ShellQuote(l.Name)
		}
		if z := ls[0].Zone; z != "" {
			c += " --zone " + core.ShellQuote(z)
		}
		out = append(out, c+" --project "+core.ShellQuote(project)+" --quiet")
		ls = ls[n:]
	}
	return out
}

// deletedData is one thing with data that terraform destroy deletes.
type deletedData struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Holds string `json:"holds"`
}

// uninstallStep is one step of a person. No step runs here.
type uninstallStep struct {
	Number    int           `json:"number"`
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	Caution   string        `json:"caution,omitempty"`
	Text      []string      `json:"text,omitempty"`
	Deletes   []deletedData `json:"deletes,omitempty"`
	Resources []leftover    `json:"resources,omitempty"`
	Commands  []string      `json:"commands,omitempty"`
	Links     []string      `json:"links,omitempty"`
}

// uninstallPlan is the answer of the dry run (--json).
type uninstallPlan struct {
	DryRun        bool            `json:"dry_run"` // always true
	Project       string          `json:"project"`
	Region        string          `json:"region"`
	Install       string          `json:"install"`
	OtherInstalls []string        `json:"other_installs"`
	Controller    string          `json:"controller"` // found, not_found or not_read
	Steps         []uninstallStep `json:"steps"`
	Keep          []string        `json:"keep"`     // no command: others use it, or this is not known
	NotRead       []string        `json:"not_read"` // reads that failed: the steps can have gaps
	Notes         []string        `json:"notes"`
	Docs          string          `json:"docs"`
}

func (p *uninstallPlan) add(s uninstallStep) {
	s.Number = len(p.Steps) + 1
	p.Steps = append(p.Steps, s)
}

type gceItem struct {
	Name   string            `json:"name"`
	Zone   string            `json:"zone"`
	Status string            `json:"status"`
	Labels map[string]string `json:"labels"`
}

func uninstallCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	dry := fs.Bool("dry-run", false, "print the steps and the delete commands; delete nothing (the only mode)")
	repo := fs.String("image-repo", "jobvm", docsurl.Links("the Artifact Registry repository of the controller image (docs/ai/gcp.md, step 3)"))
	dir := fs.String("dir", "", "the folder with the main.tf of the install; the command takes the project, the region and the name from it (default for the last step: ./jobvm-install when it has this install)")
	asJSON := fs.Bool("json", false, "print the steps as JSON")
	if err := parseFlags(fs, args, out, uninstallUsage); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("uninstall: unexpected argument %q", fs.Arg(0))
	}
	if !*dry {
		return 2, errors.New(docsurl.Links("uninstall: only --dry-run exists; it prints the steps and deletes nothing. The page: docs/uninstall.md"))
	}
	if c.provider != "gcp" {
		return 2, fmt.Errorf("uninstall: provider %q: only gcp; for a home lab see %s", c.provider, docsurl.URL("docs/uninstall.md"))
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *dir != "" {
		v, ok := readMainTF(*dir)
		if !ok {
			return 2, fmt.Errorf("uninstall: cannot read %s", filepath.Join(*dir, "main.tf"))
		}
		fillFromMainTF(&c, set, *dir)
		set["name"] = set["name"] || v.Name != ""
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
	p, err := planUninstall(ctx, api, c, *repo, *dir, set["name"])
	if err != nil {
		return 2, err
	}
	if *asJSON {
		e := json.NewEncoder(out)
		e.SetEscapeHTML(false)
		e.SetIndent("", "  ")
		return 0, e.Encode(p)
	}
	p.print(out)
	return 0, nil
}

// uninstallReads are the answers of the read calls.
type uninstallReads struct {
	facts         *gcpdoctor.Facts
	svcs          []gcpdoctor.ProjectService
	closed        []string // Cloud Run regions that the project cannot use
	svcErr        error
	found, builds []leftover
	installs      map[string]bool
	unlabeled     int // images with no install label
	buckets       []string
	bucketErr     error
	registries    []string
	registryErr   error
	events        datasetFacts
	billing       datasetFacts
	notRead       []string
}

// datasetFacts tells if a BigQuery dataset exists and how many tables it has.
type datasetFacts struct {
	Name   string // "": not in use, or it does not exist
	Tables int
	Err    error
}

func planUninstall(ctx context.Context, api gcpdoctor.API, c common, repo, dir string, nameSet bool) (*uninstallPlan, error) {
	id := provider.InstallID(c.name)
	r := readUninstall(ctx, api, c, id)
	var others []string
	for v := range r.installs {
		if v != id {
			others = append(others, v)
		}
	}
	sort.Strings(others)
	if !nameSet && len(others) > 0 {
		all := append([]string{id}, others...)
		sort.Strings(all)
		return nil, fmt.Errorf("uninstall: the project %s has more than one install (%s); give --name NAME (the Terraform name variable) of the install to remove", c.project, strings.Join(all, ", "))
	}
	f := r.facts
	p := &uninstallPlan{DryRun: true, Project: c.project, Region: c.region, Install: id, Controller: "found",
		OtherInstalls: append([]string{}, others...), Steps: []uninstallStep{}, Keep: []string{}, Notes: []string{},
		NotRead: append([]string{}, r.notRead...), Docs: docsurl.URL("docs/uninstall.md")}
	if f.Service == nil {
		p.Controller = "not_read"
		if is404(f.ServiceErr) {
			p.Controller = "not_found"
			// The install in another region: these steps would be wrong.
			if rs := gcpdoctor.InstallRegions(r.svcs, id); len(rs) > 0 && !slices.Contains(rs, c.region) {
				return nil, fmt.Errorf("uninstall: the controller of install %s is in %s, not in %s; give --region %s", id, strings.Join(rs, ", "), c.region, rs[0])
			}
		} else {
			p.NotRead = append(p.NotRead, "the controller service "+f.ServiceName()+": "+short(f.ServiceErr)+". The steps are not only for this install")
		}
	}

	folder, tool, folderOK := uninstallFolder(c, dir)
	data := r.destroyDeletes(c, p)
	// The destroy is complete when the controller and the buckets are gone.
	destroyed := p.Controller == "not_found" && r.bucketErr == nil && len(r.buckets) == 0

	if p.Controller != "not_found" {
		p.add(uninstallStep{ID: "stop_jobs", Title: "Stop new jobs",
			Text: []string{"Change the runs-on lines of the workflows to other runners. Or remove the GitHub App from the repositories: then GitHub sends no job to JobVM."}})
		text := "Wait until no job runs."
		if n := countKind(r.found, "instance"); n > 0 {
			text = fmt.Sprintf("Wait until no job runs. The install has %s now. VMs of a warm pool are part of this number.", count(n, "runner VM"))
		}
		p.add(uninstallStep{ID: "wait", Title: "Wait for the running jobs", Text: []string{text}, Commands: []string{"jobvm status " + c.install().Flags()}})
	}
	if !destroyed {
		if s, ok := backupStep(r, c); ok {
			p.add(s)
		}
	}
	for _, d := range []struct{ id, what, addr string }{{"events", "the job events", "events"}, {"billing", "the billing export", "billing"}} {
		ds := r.events
		if d.id == "billing" {
			ds = r.billing
		}
		if ds.Name == "" || ds.Tables == 0 {
			continue
		}
		s := uninstallStep{ID: "bigquery_" + d.id, Title: "Decide about the BigQuery dataset " + ds.Name,
			Caution:  "bq rm deletes the dataset with all its tables. Nobody can bring the data back.",
			Text:     []string{fmt.Sprintf("It has %s of %s. terraform destroy fails while the dataset has tables. The first command deletes it.", count(ds.Tables, "table"), d.what)},
			Commands: []string{"bq rm -r -f -d " + core.ShellQuote(c.project+":"+ds.Name)}}
		if destroyed {
			s.Text = []string{fmt.Sprintf("It has %s of %s. To keep the data, do nothing.", count(ds.Tables, "table"), d.what)}
		} else {
			s.Text = append(s.Text, "To keep the data, run only the second command: Terraform then leaves the dataset alone.")
			s.Commands = append(s.Commands, tool+" -chdir="+core.ShellQuote(folder)+" state rm "+core.ShellQuote("module.jobvm.google_bigquery_dataset."+d.addr+"[0]"))
		}
		p.add(s)
	}
	if !destroyed {
		s := uninstallStep{ID: "destroy", Title: "Destroy the resources of the Terraform module",
			Caution:  "The destroy deletes this data with no question of its own. Nobody can bring it back.",
			Deletes:  data,
			Text:     []string{"It also deletes the controller, the service accounts, the queues, the network, the instance templates, the dashboards and the alert policies. Read the plan before you type yes."},
			Commands: []string{tool + " -chdir=" + core.ShellQuote(folder) + " destroy"}}
		if !folderOK {
			s.Text = append(s.Text, "There is no folder "+folder+" with the main.tf of this install here. Go to the correct folder, or give --dir DIR.")
		}
		if p.Controller == "not_found" {
			s.Text = append([]string{"The controller is gone, but buckets of the install exist: a destroy did not end. Run it again."}, s.Text...)
		}
		p.add(s)
	}

	if len(r.found) > 0 || !destroyed {
		s := uninstallStep{ID: "leftovers", Title: "Delete what the controller made", Resources: r.found, Commands: deleteCmds(r.found, c.project)}
		if !destroyed {
			s.Text = []string{"The destroy does not delete VMs, disks, images and snapshots that the controller made. The controller can make new ones until the destroy ends. So run jobvm uninstall --dry-run again after the destroy, and use the commands of that run."}
			if len(r.found) == 0 {
				s.Text = append(s.Text, "Now there are none.")
			}
		}
		p.add(s)
	}

	r.repoStep(ctx, api, c, repo, id, p)
	mode := r.tokenStep(ctx, api, c, id, p)
	if mode != "token" {
		p.add(r.appStep(mode))
	}
	if folderOK {
		p.add(folderStep(folder))
	} else {
		p.add(uninstallStep{ID: "folder", Title: "Delete the folder of the install",
			Text: []string{"It has the main.tf, and the Terraform state with secrets. It is not here: there is no " + folder + " with the main.tf of this install. For the commands, give --dir DIR. With a state bucket, delete the state there too."}})
	}

	if r.unlabeled > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("not listed: %d images with the label jobvm and no jobvm-install label (runner images of an image build; each install of the project can use them)", r.unlabeled))
	}
	for _, b := range r.builds {
		p.Notes = append(p.Notes, fmt.Sprintf("build %s %s (%s, %s): an image build, not of this install; no command", b.Kind, b.Name, b.where(), b.Status))
	}
	if len(r.closed) > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("the project cannot use %d Cloud Run regions (no service there): %s", len(r.closed), strings.Join(r.closed, " ")))
	}
	if destroyed {
		p.Notes = append(p.Notes, fmt.Sprintf("the project has no controller and no bucket of install %s in %s: terraform destroy is complete, or --name or --region is wrong", id, c.region))
	}
	p.Notes = append(p.Notes, "the APIs, the quota preferences and the logs in _Default stay. They cost nothing, or they expire")
	return p, nil
}

// readUninstall does all reads at the same time.
func readUninstall(ctx context.Context, api gcpdoctor.API, c common, id string) *uninstallReads {
	r := &uninstallReads{installs: map[string]bool{}}
	base := "https://compute.googleapis.com/compute/v1/projects/" + c.project + "/"
	lists := []struct {
		kind, url, filter string
		items             []gceItem
		note              string
		err               error
	}{
		{kind: "instance", url: base + "aggregated/instances", filter: "labels.jobvm:*"},
		{kind: "disk", url: base + "aggregated/disks", filter: "labels.jobvm:*"},
		{kind: "image", url: base + "global/images", filter: "labels.jobvm:*"},
		{kind: "snapshot", url: base + "global/snapshots", filter: "labels.jobvm-sticky:*"},
	}
	var wg sync.WaitGroup
	for i := range lists {
		l := &lists[i]
		wg.Go(func() { l.items, l.note, l.err = listGCE(ctx, api, l.url, l.filter) })
	}
	// The Cloud Run services and jobs of all regions: another install, its
	// serverless runners or a service of the user can use the image
	// repository or the token secret of this install (read-only).
	wg.Go(func() { r.svcs, r.closed, r.svcErr = gcpdoctor.ListAllServices(ctx, api, c.project) })
	wg.Go(func() { r.buckets, r.bucketErr = installBuckets(ctx, api, c) })
	wg.Go(func() { r.registries, r.registryErr = installRegistries(ctx, api, c, id) })
	wg.Go(func() { r.events = readDataset(ctx, api, c.project, strings.ReplaceAll(c.name+"_events", "-", "_")) })
	wg.Go(func() {
		r.facts = gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
		if ds := r.facts.Get("JOBVM_BILLING_DATASET", ""); ds != "" {
			r.billing = readDataset(ctx, api, c.project, ds)
		}
	})
	wg.Wait()

	for _, l := range lists {
		if l.err != nil {
			r.notRead = append(r.notRead, l.kind+"s: "+short(l.err))
			continue
		}
		if l.note != "" {
			r.notRead = append(r.notRead, l.kind+"s: "+l.note)
		}
		r.take(l.kind, l.items, id)
	}
	// VMs first: a disk in use cannot be deleted.
	order := []string{"instance", "disk", "image", "snapshot"}
	sort.SliceStable(r.found, func(i, j int) bool {
		a, b := r.found[i], r.found[j]
		if a.Kind != b.Kind {
			return slices.Index(order, a.Kind) < slices.Index(order, b.Kind)
		}
		if a.Zone != b.Zone {
			return a.Zone < b.Zone
		}
		return a.Name < b.Name
	})
	if r.svcErr == nil {
		for _, v := range gcpdoctor.Installs(r.svcs) {
			r.installs[v] = true
		}
	}
	if r.bucketErr != nil {
		r.notRead = append(r.notRead, "buckets: "+short(r.bucketErr))
	}
	if r.registryErr != nil {
		r.notRead = append(r.notRead, "image repositories of the module: "+short(r.registryErr))
	}
	for _, d := range []datasetFacts{r.events, r.billing} {
		if d.Err != nil {
			r.notRead = append(r.notRead, "BigQuery dataset "+d.Name+": "+short(d.Err)+". When it has tables, terraform destroy fails")
		}
	}
	return r
}

// take sorts the resources of one list: of this install, of an image build,
// or of others.
func (r *uninstallReads) take(kind string, items []gceItem, id string) {
	for _, it := range items {
		l := leftover{Kind: kind, Name: it.Name, Zone: path.Base(it.Zone), Status: it.Status}
		if l.Zone == "." || l.Zone == "/" {
			l.Zone = ""
		}
		label := it.Labels["jobvm"]
		switch {
		case label == "packer-build":
			// A VM or disk of an image build (images/*.pkr.hcl). It is
			// of no install; Packer deletes it at the end of the build.
			r.builds = append(r.builds, l)
			continue
		case terraformKinds[label]:
			continue
		}
		if v := it.Labels[provider.LabelInstall]; v != "" {
			r.installs[v] = true
		}
		if kind == "image" {
			// A runner image of a build has the label jobvm=runner and
			// no jobvm-install label. Each install of the project can
			// use it (image_x64 = .../family/...). Only an image with
			// the label of this install is a leftover of this install.
			if it.Labels[provider.LabelInstall] != id {
				if it.Labels[provider.LabelInstall] == "" {
					r.unlabeled++
				}
				continue
			}
		} else if provider.InstallOf(it.Labels) != id {
			continue
		}
		r.found = append(r.found, l)
	}
}

// installBuckets returns the buckets of the module: NAME-KIND-PROJECT-HEX.
// Another install can have a name that starts with this name, so the full
// name must fit.
func installBuckets(ctx context.Context, api gcpdoctor.API, c common) ([]string, error) {
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(c.name) + `-(artifacts|cache|profiles)-` + regexp.QuoteMeta(c.project) + `-[0-9a-f]+$`)
	var out []string
	err := pages.Each(20, func(tok string) (string, error) {
		var page struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		u := "https://storage.googleapis.com/storage/v1/b?project=" + url.QueryEscape(c.project) + "&prefix=" + url.QueryEscape(c.name+"-") + "&fields=" + url.QueryEscape("items(name),nextPageToken")
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &page); err != nil {
			return "", err
		}
		for _, b := range page.Items {
			if re.MatchString(b.Name) {
				out = append(out, b.Name)
			}
		}
		return page.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// installRegistries returns the image repositories in the region with the
// label of the install. The Terraform module makes them.
func installRegistries(ctx context.Context, api gcpdoctor.API, c common, id string) ([]string, error) {
	var out []string
	err := pages.Each(20, func(tok string) (string, error) {
		var page struct {
			Repositories []struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"repositories"`
			Next string `json:"nextPageToken"`
		}
		u := "https://artifactregistry.googleapis.com/v1/projects/" + c.project + "/locations/" + c.region + "/repositories?pageSize=100"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &page); err != nil {
			return "", err
		}
		for _, r := range page.Repositories {
			if r.Labels[provider.LabelInstall] == id {
				out = append(out, path.Base(r.Name))
			}
		}
		return page.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// readDataset counts the tables of a dataset. No dataset gives no name.
func readDataset(ctx context.Context, api gcpdoctor.API, project, name string) datasetFacts {
	var t struct {
		Total int `json:"totalItems"`
	}
	err := api.Get(ctx, "https://bigquery.googleapis.com/bigquery/v2/projects/"+url.PathEscape(project)+"/datasets/"+url.PathEscape(name)+"/tables?maxResults=1", &t)
	if is404(err) {
		return datasetFacts{}
	}
	return datasetFacts{Name: name, Tables: t.Total, Err: err}
}

// destroyDeletes lists the data that terraform destroy deletes. Its own
// database of the user stays: it goes into the keep list of p.
func (r *uninstallReads) destroyDeletes(c common, p *uninstallPlan) []deletedData {
	f := r.facts
	var out []deletedData
	add := func(kind, name, holds string) {
		if name != "" && !slices.ContainsFunc(out, func(d deletedData) bool { return d.Kind == kind && d.Name == name }) {
			out = append(out, deletedData{kind, name, holds})
		}
	}
	buckets := append([]string{}, r.buckets...)
	if r.bucketErr != nil { // the settings of the controller name two of them
		for _, k := range []string{"JOBVM_STATE_BUCKET", "JOBVM_CACHE_BUCKET"} {
			if b := f.Get(k, ""); b != "" {
				buckets = append(buckets, b)
			}
		}
	}
	for _, b := range buckets {
		switch rest := strings.TrimPrefix(b, c.name+"-"); {
		case strings.HasPrefix(rest, "cache-"):
			add("bucket", b, "the data of actions/cache, the build caches and the git mirrors")
		case strings.HasPrefix(rest, "profiles-"):
			add("bucket", b, "the eBPF profiles")
		default:
			add("bucket", b, "the state of the controller: the license state, the spend state, the job counts and the findings of the optimizer")
		}
	}
	if a := f.Get("JOBVM_CONSOLE_DB", ""); a != "" {
		proj, db, _ := strings.Cut(strings.TrimPrefix(a, "firestore://"), "/")
		switch {
		case !strings.HasPrefix(a, "firestore://"):
			p.Keep = append(p.Keep, "your own database of the console: JobVM did not make it. Its records stay")
		case proj == c.project && db == c.name+"-console":
			add("Firestore database", db, "the database of the console: one record for each job, and the sums of each day")
		default:
			p.Keep = append(p.Keep, fmt.Sprintf("your own database of the console %s: JobVM did not make it. When only this install used it: gcloud firestore databases delete --project=%s --database=%s", db, core.ShellQuote(proj), core.ShellQuote(db)))
		}
	}
	if ds := f.Get("JOBVM_INSIGHTS_DATASET", ""); ds != "" {
		add("log bucket", c.name+"-insights", "the facts of the jobs")
		add("BigQuery dataset", ds[strings.LastIndex(ds, ".")+1:], "the views and the tables of the facts of the jobs")
	}
	for _, n := range r.registries {
		add("image repository", n, "cached images; the source of the images is not here")
	}
	var secrets []string
	for _, ref := range f.Secrets {
		n := ref.Secret[strings.LastIndex(ref.Secret, "/")+1:]
		if rest, ok := strings.CutPrefix(n, c.name+"-"); ok && slices.Contains([]string{"webhook-secret", "github-app", "setup-token", "console-token", "serverless-seal-key"}, rest) && !slices.Contains(secrets, n) {
			secrets = append(secrets, n)
		}
	}
	sort.Strings(secrets)
	for _, n := range secrets {
		holds := "a secret of the install"
		if strings.HasSuffix(n, "-github-app") {
			holds = "the private key of the GitHub App. Without it, the App cannot work again: a new install needs a new App"
		}
		add("secret", n, holds)
	}
	if k := f.Get("JOBVM_ATTEST_KEY", ""); strings.Contains(k, "/keyRings/"+c.name+"-attest-") {
		add("signing key", "runtime-attestation", "the key of the attestations. To verify old attestations later, save its public key now: gcloud kms keys versions get-public-key")
	}
	return out
}

// backupStep copies the state of the controller. ok is false when no bucket
// is known.
func backupStep(r *uninstallReads, c common) (uninstallStep, bool) {
	b := r.facts.Get("JOBVM_STATE_BUCKET", "")
	for _, n := range r.buckets {
		if b == "" && strings.HasPrefix(n, c.name+"-artifacts-") {
			b = n
		}
	}
	if b == "" {
		return uninstallStep{}, false
	}
	return uninstallStep{ID: "backup", Title: "Copy the data that you want to keep",
		Text:     []string{"The destroy step below names the data that it deletes. This command copies the state of the controller. For a new install, also keep the license_id line of main.tf."},
		Commands: []string{"gcloud storage cp -r " + core.ShellQuote("gs://"+b+"/state") + " ./jobvm-state-backup"}}, true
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
	return "keep it until a read of the Cloud Run services and jobs of the project succeeds (" + core.Trunc(textcut.Printable(svcErr.Error()), 120) + "); run the dry run again"
}

func short(err error) string { return core.Trunc(textcut.Printable(err.Error()), 200) }

// ifItExists is the text of a delete command when the read of the resource
// failed and nothing else uses it.
func ifItExists(err error) []string {
	return []string{"not read (" + core.Trunc(textcut.Printable(err.Error()), 120) + "); no Cloud Run service or job of the project uses it. Run the command only if it exists."}
}

// repoStep adds the step of the controller image repository. It has a
// delete command only when the repository exists or was not read, and
// no other Cloud Run service or job of the project uses it.
func (r *uninstallReads) repoStep(ctx context.Context, api gcpdoctor.API, c common, repo, id string, p *uninstallPlan) {
	ru := "https://artifactregistry.googleapis.com/v1/projects/" + c.project + "/locations/" + c.region + "/repositories/" + url.PathEscape(repo)
	var a struct {
		Name string `json:"name"`
	}
	err := api.Get(ctx, ru, &a)
	head := fmt.Sprintf("the image repository %s (%s): ", repo, c.region)
	if is404(err) {
		return // an install with the public image has none
	}
	if r.svcErr != nil {
		p.Keep = append(p.Keep, head+notReadLine(r.svcErr))
		return
	}
	if users := gcpdoctor.ImageRepoUsers(r.svcs, c.project, c.region, repo, id); len(users) > 0 {
		p.Keep = append(p.Keep, head+keepLine(users))
		return
	}
	s := uninstallStep{ID: "image_repository", Title: fmt.Sprintf("Delete the image repository %s (%s)", repo, c.region),
		Text:     []string{"You made it for your own controller image. No other Cloud Run service or job of the project uses it."},
		Commands: []string{fmt.Sprintf("gcloud artifacts repositories delete %s --location %s --project %s", core.ShellQuote(repo), core.ShellQuote(c.region), core.ShellQuote(c.project))}}
	if err != nil {
		s.Text = ifItExists(err)
	}
	p.add(s)
}

// tokenStep adds the step of the token secret and the webhook (token mode
// only). It returns the mode of the install: "app", "token" or "" (not
// known). The name comes from GITHUB_TOKEN of the controller of the install
// (jobvm init --token-secret can give another name). When the controller
// does not exist (after terraform destroy) or was not read, the step
// uses the default name NAME-github-token, if that secret exists. The
// read gets the metadata of a secret, never its value. A secret that
// another Cloud Run service or job reads gets "keep it", and a secret
// whose users were not read too.
func (r *uninstallReads) tokenStep(ctx context.Context, api gcpdoctor.API, c common, id string, p *uninstallPlan) (mode string) {
	name, found := "", false
	if r.svcErr == nil {
		name, found = gcpdoctor.TokenSecret(r.svcs, c.region, id)
	}
	if found && name == "" {
		return "app" // the controller has no token
	}
	var readErr error
	if found {
		mode = "token"
	} else {
		if _, ok := r.facts.Secrets["JOBVM_GITHUB_APP"]; ok {
			mode = "app"
		}
		name = c.name + "-github-token"
		var sec struct {
			Name string `json:"name"`
		}
		readErr = api.Get(ctx, "https://secretmanager.googleapis.com/v1/projects/"+c.project+"/secrets/"+url.PathEscape(name), &sec)
		if is404(readErr) {
			return mode // App mode, or no secret with the default name
		}
	}
	webhook := "Remove the webhook of JobVM in the settings of each repository (Webhooks)."
	head := fmt.Sprintf("the token secret %s (token mode): ", name)
	keep := ""
	if r.svcErr != nil {
		keep = notReadLine(r.svcErr)
	} else if users := gcpdoctor.SecretUsers(r.svcs, c.region, name, id); len(users) > 0 {
		keep = keepLine(users)
	}
	if keep != "" {
		p.Keep = append(p.Keep, head+keep)
		if mode == "token" {
			p.add(uninstallStep{ID: "webhook", Title: "Remove the webhook on GitHub", Text: []string{webhook}})
		}
		return mode
	}
	s := uninstallStep{ID: "token", Title: fmt.Sprintf("Remove the webhook and the token secret %s (token mode)", name),
		Text:     []string{webhook},
		Commands: []string{fmt.Sprintf("gcloud secrets delete %s --project %s", core.ShellQuote(name), core.ShellQuote(c.project))}}
	if readErr != nil {
		s.Text = append(s.Text, "The secret: "+ifItExists(readErr)[0])
	}
	p.add(s)
	return mode
}

// appStep is the step on GitHub. The dry run does not read the secret of
// the App, so it does not know the name of the App.
func (r *uninstallReads) appStep(mode string) uninstallStep {
	web := "https://github.com"
	if h, err := cliHost(r.facts.Get("JOBVM_GITHUB_HOST", "")); err == nil {
		web = strings.TrimRight(h.Web(), "/")
	}
	s := uninstallStep{ID: "github_app", Title: "Delete the GitHub App", Links: []string{web + "/settings/apps"},
		Text: []string{"Open the page of the account that owns the App: the first link is for a personal account, the others are for an organization. Open the App, then Advanced, then Delete GitHub App. This also removes the App from all repositories."}}
	for _, o := range r.facts.List("JOBVM_ALLOWED_OWNERS") {
		s.Links = append(s.Links, web+"/organizations/"+url.PathEscape(o)+"/settings/apps")
	}
	if len(s.Links) == 1 {
		s.Links = append(s.Links, web+"/organizations/ORG/settings/apps")
	}
	if r.facts.Service != nil && r.facts.Service.URI != "" {
		s.Text = append(s.Text, "The App of this install has a webhook address that starts with "+textcut.Printable(r.facts.Service.URI))
	}
	if mode == "" {
		s.Text = append(s.Text, "An install with a token has no App: then remove the webhook in the settings of the repository.")
	}
	return s
}

// uninstallFolder finds the folder of the install and the tool for it. ok
// is false when the folder has no main.tf of this install.
func uninstallFolder(c common, dir string) (folder, tool string, ok bool) {
	folder = dir
	if folder == "" {
		folder = installDir
	}
	tool = "terraform"
	v, read := readMainTF(folder)
	name := v.Name
	if name == "" {
		name = "jobvm"
	}
	if !read || v.Project != "" && v.Project != c.project || v.Region != "" && v.Region != c.region || name != c.name {
		return folder, tool, false
	}
	if t, err := applyIaC(folder); err == nil {
		tool = t
	}
	return folder, tool, true
}

var (
	reStateBlock  = regexp.MustCompile(`(?ms)^\s*backend\s+"gcs"\s*\{(.*?)^\s*\}`)
	reStateBucket = regexp.MustCompile(`(?m)^\s*bucket\s*=\s*"([a-z0-9._-]+)"`)
	reStatePrefix = regexp.MustCompile(`(?m)^\s*prefix\s*=\s*"([^"$%]+)"`)
)

// folderStep deletes the local folder, and the state in a state bucket.
func folderStep(folder string) uninstallStep {
	s := uninstallStep{ID: "folder", Title: "Delete the folder of the install",
		Caution:  "Do this last. Without the Terraform state, no destroy is possible.",
		Text:     []string{"The Terraform state holds secrets. Save the license_id line of main.tf when you want to install again."},
		Commands: []string{"rm -rf " + core.ShellQuote(folder)}}
	if base := filepath.Base(filepath.Clean(folder)); base == "." || base == ".." || base == "/" {
		s.Commands = []string{} // never a command that deletes the current folder
	} else {
		s.Text = append(s.Text, "First make sure that the folder has nothing else that you need.")
	}
	b, err := os.ReadFile(filepath.Join(folder, "main.tf"))
	if err != nil {
		return s
	}
	block := reStateBlock.FindStringSubmatch(string(b))
	if block == nil {
		return s
	}
	bucket, prefix := reStateBucket.FindStringSubmatch(block[1]), reStatePrefix.FindStringSubmatch(block[1])
	if bucket == nil || prefix == nil || strings.Trim(prefix[1], "/ ") == "" {
		// Never a command for a full bucket: others can have a state there.
		s.Text = append(s.Text, "The state is in a bucket: see the backend block of main.tf. Delete only the state of this install there.")
		return s
	}
	s.Text = append(s.Text, "The command with gcloud deletes the state in the bucket, with all its versions.")
	s.Commands = append([]string{"gcloud storage rm --recursive --all-versions " + core.ShellQuote("gs://"+bucket[1]+"/"+strings.Trim(prefix[1], "/"))}, s.Commands...)
	return s
}

func countKind(ls []leftover, kind string) (n int) {
	for _, l := range ls {
		if l.Kind == kind {
			n++
		}
	}
	return n
}

func (p *uninstallPlan) print(out io.Writer) {
	fmt.Fprintf(out, "jobvm uninstall --dry-run: install %s in project %s (read-only; nothing changes)\n", p.Install, p.Project)
	if len(p.OtherInstalls) > 0 {
		fmt.Fprintf(out, "Other installs in the project: %s. Nothing below is of them.\n", strings.Join(p.OtherInstalls, ", "))
	}
	for _, n := range p.NotRead {
		fmt.Fprintf(out, "not read: %s\n", textcut.Printable(n))
	}
	fmt.Fprintf(out, "\nThe steps for this install (%d). JobVM does none of them for you:\n", len(p.Steps))
	for _, s := range p.Steps {
		fmt.Fprintf(out, "\n%d. %s\n", s.Number, s.Title)
		if s.Caution != "" {
			fmt.Fprintln(out, wrapLine("   CAUTION: "+s.Caution, "   "))
		}
		for _, d := range s.Deletes {
			fmt.Fprintln(out, wrapLine(fmt.Sprintf("   - %s %s: %s", d.Kind, d.Name, d.Holds), "     "))
		}
		for _, t := range s.Text {
			fmt.Fprintln(out, wrapLine("   "+t, "   "))
		}
		for _, l := range s.Resources {
			fmt.Fprintf(out, "   - %s %s (%s, %s)\n", l.Kind, textcut.Printable(l.Name), l.where(), l.Status)
		}
		for _, l := range append(append([]string{}, s.Links...), s.Commands...) {
			fmt.Fprintln(out, "     "+textcut.Printable(l))
		}
	}
	for _, sec := range []struct {
		title string
		lines []string
	}{{"Keep", p.Keep}, {"Notes", p.Notes}} {
		if len(sec.lines) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n%s:\n", sec.title)
		for _, l := range sec.lines {
			fmt.Fprintln(out, "  - "+textcut.Printable(l))
		}
	}
	fmt.Fprintf(out, "\nMore about each step: %s\n", p.Docs)
}

// listGCE reads a Compute Engine list (global or aggregated) with a
// filter, at most 20 pages. note names what the list did not read: the
// unreachable zones of an aggregated list, or the other pages of a list
// that does not end.
func listGCE(ctx context.Context, api gcpdoctor.API, u, filter string) (items []gceItem, note string, err error) {
	var all []gceItem
	var unreachable []string
	err = pages.Each(20, func(tok string) (string, error) {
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
			return "", err
		}
		items, err := gceItems(page.Items)
		if err != nil {
			return "", err
		}
		all = append(all, items...)
		unreachable = append(unreachable, page.Unreachables...)
		return page.Next, nil
	})
	if err != nil && !errors.Is(err, pages.ErrIncomplete) {
		return nil, "", err
	}
	var n []string
	if len(unreachable) > 0 {
		n = append(n, "the zones "+strings.Join(unreachable, " ")+" did not answer; run the dry run again")
	}
	if err != nil {
		n = append(n, err.Error())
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
