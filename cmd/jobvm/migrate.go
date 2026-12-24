// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/migrate"
)

var migrateUsage = docsurl.Links(`usage: jobvm migrate [--dir .] [--write] [--from LIST] [--standard-cpu 2] [--full-image] [--tf DIR] [--json]

  Rewrites the runs-on values in DIR/.github/workflows/*.yml and *.yaml
  from the labels of other runners (GitHub-hosted, RunsOn, Blacksmith,
  WarpBuild, Namespace, Ubicloud, Depot, BuildJet, Backmesh, Cirrus
  Runners, gcrunner) to JobVM labels of the same size. Without --write,
  it prints a unified diff and changes nothing. It changes only the
  runs-on value and keeps the comments and the format. It reports each
  value that it cannot map (expressions, macOS, unknown labels) with the
  reason. It reads a local checkout only. It never writes to GitHub.
  A pull request will come later through the separate PR-writing
  GitHub App, not through the runner App.

  RunsOn labels: when the workflows have RunsOn labels, the install
  needs runson_labels = true (the default is false). With --tf DIR (the
  folder of jobvm init) and --write, jobvm migrate sets it in DIR/main.tf
  and says so. Then run terraform plan and apply.

  Exit code: 0 when there is nothing to change or after --write; 1 when
  there are changes and no --write; 2 on an error.
  Mapping table: docs/migrate/labels.md.
`)

// migrateReport is the JSON output of jobvm migrate.
type migrateReport struct {
	Changes   []migrate.Change `json:"changes"`
	NotMapped []migrate.Skip   `json:"not_mapped"`
	Files     int              `json:"files_changed"`
	Written   bool             `json:"written"`
	Summary   migrate.Summary  `json:"summary"`
	// RunsOn is true when the workflows have RunsOn labels: the install
	// needs runson_labels = true.
	RunsOn bool `json:"runson_labels"`
	// Config is the main.tf where jobvm migrate set runson_labels = true.
	Config string `json:"config_written,omitempty"`
}

// migrateCmd is "jobvm migrate".
func migrateCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, migrateUsage); fs.PrintDefaults() }
	dir := fs.String("dir", ".", "the repository checkout")
	write := fs.Bool("write", false, "change the files in place")
	from := fs.String("from", "", "the sources to rewrite, comma-separated (default all): "+strings.Join(migrate.Sources, ","))
	stdCPU := fs.Int("standard-cpu", migrate.DefaultStandardCPU, "vCPU count for a standard GitHub-hosted label (ubuntu-latest)")
	full := fs.Bool("full-image", false, "add image=full (the GitHub-hosted software set; the install must define the alias)")
	asJSON := fs.Bool("json", false, "print the changes as JSON")
	tfDir := fs.String("tf", "", "the folder that jobvm init wrote: with RunsOn labels in the workflows and --write, set runson_labels = true in its main.tf")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("migrate: unexpected argument %q", fs.Arg(0))
	}
	if *stdCPU < 1 {
		return 2, fmt.Errorf("migrate: --standard-cpu must be 1 or more")
	}
	src, err := migrate.ParseFrom(*from)
	if err != nil {
		return 2, err
	}
	// The engine (migrate.NewPlan) works on bytes; LocalDir reads the
	// checkout. A console page and the PR-writing App can use the same plan.
	files, err := migrate.LocalDir{Dir: *dir}.Workflows(ctx)
	if err != nil {
		return 2, err
	}
	plan := migrate.NewPlan(files, migrate.Options{From: src, StandardCPU: *stdCPU, FullImage: *full})
	rs := plan.Files
	for i := range rs {
		rs[i].Path = filepath.Join(*dir, filepath.FromSlash(rs[i].Rel))
	}
	rep := migrateReport{Changes: plan.Changes(), NotMapped: plan.Skips(), Files: plan.Summary.FilesChanged, Summary: plan.Summary,
		RunsOn: hasRunsOnLabels(files)}
	if *write && rep.Files > 0 {
		if err := migrate.WriteFiles(rs); err != nil {
			return 2, err
		}
		rep.Written = true
	}
	tfPath := ""
	if *tfDir != "" {
		tfPath = filepath.Join(*tfDir, "main.tf")
	}
	if rep.RunsOn && *write && tfPath != "" {
		changed, err := setRunsOnLabels(tfPath)
		if err != nil {
			return 2, err
		}
		if changed {
			rep.Config = tfPath
		}
	}
	code := 0
	if len(rep.Changes) > 0 && !*write {
		code = 1
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return code, enc.Encode(rep)
	}
	for _, r := range rs {
		fmt.Fprint(out, r.Diff())
	}
	if len(rep.Changes) > 0 {
		fmt.Fprintln(out)
	}
	noun := "files"
	if rep.Files == 1 {
		noun = "file"
	}
	fmt.Fprintf(out, "%d changes in %d %s", len(rep.Changes), rep.Files, noun)
	switch {
	case rep.Written:
		fmt.Fprintln(out, " (written).")
	case len(rep.Changes) > 0:
		fmt.Fprintln(out, ". Run with --write to change the files.")
	default:
		fmt.Fprintln(out, ".")
	}
	var notes []migrate.Change
	for _, c := range rep.Changes {
		if c.Note != "" {
			notes = append(notes, c)
		}
	}
	if len(notes) > 0 {
		fmt.Fprintln(out, "\nNotes:")
		for _, c := range notes {
			fmt.Fprintf(out, "  %s:%d: %s -> %s: %s\n", c.File, c.Line, c.Old, c.New, c.Note)
		}
	}
	if len(rep.NotMapped) > 0 {
		fmt.Fprintf(out, "\nNot mapped (%d):\n", len(rep.NotMapped))
		for _, s := range rep.NotMapped {
			fmt.Fprintf(out, "  %s:%d: %s: %s\n", s.File, s.Line, s.Value, s.Reason)
		}
	}
	if rep.RunsOn {
		fmt.Fprintln(out, docsurl.Links("\nRunsOn labels: the workflows have RunsOn labels. During the move, the install needs runson_labels = true (default false; docs/runson-compat.md)."))
		switch {
		case rep.Config != "":
			fmt.Fprintf(out, "jobvm migrate: set runson_labels = true in %s. Run terraform plan, read the plan, then terraform apply.\n", rep.Config)
		case tfPath != "" && *write:
			fmt.Fprintf(out, "%s has runson_labels = true already.\n", tfPath)
		case tfPath != "":
			fmt.Fprintf(out, "With --write, jobvm migrate sets runson_labels = true in %s.\n", tfPath)
		default:
			fmt.Fprintln(out, "Set runson_labels = true in the module block of your main.tf (or run again with --tf DIR --write), then apply.")
		}
	}
	return code, nil
}

// reRunsOnLabel finds a RunsOn label (runs-on=ID/... or runs-on/...).
// The workflow key "runs-on:" has a colon, so it does not match.
var reRunsOnLabel = regexp.MustCompile(`runs-on[=/]`)

// hasRunsOnLabels tells if a workflow file has a RunsOn label. It reads
// the files before the rewrite: a label that --from keeps is also a
// RunsOn job.
func hasRunsOnLabels(files []migrate.File) bool {
	for _, f := range files {
		if reRunsOnLabel.Match(f.Data) {
			return true
		}
	}
	return false
}

// reRunsOnKnob is the runson_labels line of a main.tf: the knob comment
// of jobvm init ("# runson_labels = false") or a set value.
var reRunsOnKnob = regexp.MustCompile(`(?m)^([ \t]*)(?:#[ \t]*)?runson_labels[ \t]*=.*$`)

// runsOnLine is the line that jobvm migrate writes.
var runsOnLine = docsurl.Links("runson_labels = true # jobvm migrate: the workflows have RunsOn labels (docs/runson-compat.md)")

// setRunsOnLabels sets runson_labels = true in the main.tf of jobvm init.
// It changes the knob line, or adds the line after module "jobvm" {. It
// returns false when the file has the value already.
func setRunsOnLabels(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("--tf: %w", err)
	}
	s := string(b)
	if m := reRunsOnKnob.FindStringSubmatchIndex(s); m != nil {
		line := strings.TrimSpace(s[m[0]:m[1]])
		if strings.HasPrefix(line, "runson_labels") && strings.Contains(strings.SplitN(line, "#", 2)[0], "true") {
			return false, nil
		}
		s = s[:m[0]] + s[m[2]:m[3]] + runsOnLine + s[m[1]:]
	} else {
		i := strings.Index(s, "module \"jobvm\" {\n")
		if i < 0 {
			return false, fmt.Errorf("--tf: %s has no module \"jobvm\" block; set runson_labels = true by hand", path)
		}
		i += len("module \"jobvm\" {\n")
		s = s[:i] + "  " + runsOnLine + "\n" + s[i:]
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(path, []byte(s), fi.Mode().Perm())
}
