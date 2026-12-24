// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The first settings of an install (env, max_vms, max_vcpus and egress) as flags of
// "jobvm install", and the rules that keep installs apart: a second run
// does not change main.tf, and a second install needs its own name.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// defaultEnvName is the env of an install with no env line.
const defaultEnvName = "production"

// The help texts of --max-vms, --max-vcpus, --egress and --env of jobvm
// init and jobvm install.
const (
	maxVMsUsage   = "gcp: the most runner VMs at the same time (module max_vms; 0: no cap); also the peak of the quota plan (0: 10)"
	maxVCPUsUsage = "gcp: the most vCPUs of all runner VMs at the same time (module max_vcpus; 0: no cap); a job that alone asks for more fails"
	egressUsage   = "gcp: the egress of the runner VMs (module egress): external_ip (the default), nat, managed_proxy, self_nat, proxy, existing"
	envUsage      = "the env of the install (label part env=NAME); a second install in a project needs its own env (default production)"
)

// tfAttr is a line NAME = VALUE of the module block of a main.tf.
type tfAttr struct {
	Set     bool   // the block has the line, and the value is not null
	Literal bool   // the value is a string or a number, not an expression
	Value   string // the literal value
}

// tfAttrOf reads one attribute of a block (the result of moduleBlock).
func tfAttrOf(block, name string) tfAttr {
	m := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(name) + `[ \t]*=[ \t]*([^\r\n]*)`).FindStringSubmatch(block)
	if m == nil {
		return tfAttr{}
	}
	v := strings.TrimSpace(m[1])
	if v == "null" {
		return tfAttr{}
	}
	if _, err := strconv.Atoi(v); err == nil {
		return tfAttr{Set: true, Literal: true, Value: v}
	}
	if s, err := strconv.Unquote(v); err == nil && v[0] == '"' && !strings.Contains(v, "${") && !strings.Contains(v, "%{") {
		return tfAttr{Set: true, Literal: true, Value: s}
	}
	return tfAttr{Set: true}
}

// installSettings are the first settings of the install for --json. null:
// main.tf has an expression, so jobvm does not know the value.
type installSettings struct {
	Env      *string `json:"env"`
	MaxVMs   *int    `json:"max_vms"`   // 0: no cap
	MaxVCPUs *int    `json:"max_vcpus"` // 0: no cap
	Egress   *string `json:"egress"`
}

func (s installSettings) String() string {
	env, egress := "not known", "not known"
	limit := func(n *int) string {
		switch {
		case n == nil:
			return "not known"
		case *n == 0:
			return "0 (no cap)"
		}
		return strconv.Itoa(*n)
	}
	if s.Env != nil {
		env = *s.Env
	}
	if s.Egress != nil {
		egress = *s.Egress
	}
	return "env " + env + ", max_vms " + limit(s.MaxVMs) + ", max_vcpus " + limit(s.MaxVCPUs) + ", egress " + egress
}

// settings returns the settings of the command, or of main.tf after
// takeSettings.
func (o *initOpts) settings() installSettings {
	var s installSettings
	if !o.notLiteral["env"] {
		env := o.Env
		if env == "" {
			env = defaultEnvName
		}
		s.Env = &env
	}
	if !o.notLiteral["max_vms"] {
		n := o.MaxVMs
		s.MaxVMs = &n
	}
	if !o.notLiteral["max_vcpus"] {
		n := o.MaxVCPUs
		s.MaxVCPUs = &n
	}
	if !o.notLiteral["egress"] {
		egress := o.Egress
		if egress == "" {
			egress = gcpdoctor.DefaultEgress
		}
		s.Egress = &egress
	}
	return s
}

// takeSettings compares --env, --max-vms, --max-vcpus and --egress with
// an existing main.tf. A flag with another value is an error: jobvm install never
// changes main.tf, and it does not ignore a flag in silence. A setting
// with no flag gets the value of main.tf.
//
// With no module "jobvm" block, for example after a rename of the module,
// no setting is known.
func (o *initOpts) takeSettings(mainTF string) error {
	block := moduleBlock(mainTF)
	defEgress := gcpdoctor.DefaultEgress
	if tfAttrOf(block, "existing_subnetwork").Set {
		defEgress = "existing" // the rule of the module
	}
	o.notLiteral = map[string]bool{}
	for _, f := range []struct {
		flag, name string
		given      bool
		want, def  string
		set        func(string)
	}{
		{"env", "env", o.envSet, o.Env, defaultEnvName, func(v string) { o.Env = v }},
		{"max-vms", "max_vms", o.maxVMsSet, strconv.Itoa(o.MaxVMs), "0", func(v string) { o.MaxVMs, _ = strconv.Atoi(v) }},
		{"max-vcpus", "max_vcpus", o.maxVCPUsSet, strconv.Itoa(o.MaxVCPUs), "0", func(v string) { o.MaxVCPUs, _ = strconv.Atoi(v) }},
		{"egress", "egress", o.egressSet, o.Egress, defEgress, func(v string) { o.Egress = v }},
	} {
		a := tfAttrOf(block, f.name)
		if f.name == "env" {
			a.Value = strings.ToLower(strings.TrimSpace(a.Value)) // as complete does for --env
		}
		why := "main.tf sets " + f.name + " with an expression"
		if block == "" {
			a = tfAttr{Set: true}
			why = "main.tf has no module \"jobvm\" block"
		}
		have := a.Value
		if !a.Set || have == "" {
			have = f.def
		}
		if a.Set && !a.Literal {
			if f.given {
				return fmt.Errorf("%s, so jobvm install cannot compare it with --%s. jobvm install does not change main.tf: leave out --%s, and edit main.tf to change the value", why, f.flag, f.flag)
			}
			o.notLiteral[f.name] = true
			// Not the default of the flag: the value is not known.
			f.set(map[string]string{"max_vms": "0", "max_vcpus": "0"}[f.name])
			continue
		}
		if !f.given {
			f.set(have)
			continue
		}
		want := f.want
		if want == "" {
			want = f.def
		}
		if want == have || (f.name == "max_vms" && o.fittedCap(have)) {
			continue
		}
		q := hcl
		if f.name == "max_vms" || f.name == "max_vcpus" {
			q = func(s string) string { return s }
		}
		is := "main.tf has " + f.name + " = " + q(have)
		if !a.Set {
			is = "main.tf has no " + f.name + " line (the default is " + f.def + ")"
		}
		return fmt.Errorf("%s, and the command has --%s %s. jobvm install does not change main.tf. To change this install, set %s = %s in main.tf and run the command again. To keep the value, leave out --%s. For a second install, give another --dir, --name and --env",
			is, f.flag, want, f.name, q(want), f.flag)
	}
	return nil
}

// fittedCap tells if the max_vms of main.tf can come from --fit-quotas
// with the peak of this command: then it is not over the peak.
func (o *initOpts) fittedCap(have string) bool {
	n, err := strconv.Atoi(have)
	return err == nil && o.FitQuotas && n > 0 && n <= o.peak()
}

// egressValue is the variable that an egress mode needs from the user,
// with an example. "": none.
func egressValue(egress string) (name, example string) {
	switch egress {
	case "proxy":
		return "http_proxy", "http://10.0.0.5:3128"
	case "existing":
		return "existing_subnetwork", "projects/PROJECT/regions/REGION/subnetworks/SUBNET"
	}
	return "", ""
}

// egressReady stops before the plan when the egress mode needs a value
// that main.tf does not have.
func (o *initOpts) egressReady() error {
	name, example := egressValue(o.Egress)
	if name == "" {
		return nil
	}
	p := filepath.Join(o.Dir, "main.tf")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if tfAttrOf(moduleBlock(string(b)), name).Set {
		return nil
	}
	return errStop{fmt.Sprintf("egress = %q needs a value that only you know: set %s in %s, for example %s", o.Egress, name, p, hcl(example))}
}

// checkNameFree refuses a new folder for the name of an install that the
// project has. The service account of the controller has the name of the
// install, and it is global in the project, so the check finds an install
// in each region. A folder with a Terraform state is the folder of the
// install itself.
func (o *initOpts) checkNameFree(ctx context.Context, api gcpdoctor.API, out io.Writer) error {
	if o.Force || isDir(filepath.Join(o.Dir, ".terraform")) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(o.Dir, "terraform.tfstate")); err == nil {
		return nil
	}
	exists, err := installExists(ctx, api, o.Project, o.Name)
	if err != nil {
		fmt.Fprintf(out, "name check: not done (%s). Before the apply, make sure that no install of the project has the name %q (--name)\n", core.Trunc(err.Error(), 120), o.Name)
		return nil
	}
	if !exists {
		return nil
	}
	return refuse(nextOtherName, "refused: project %s already has an install with the name %q (the service account %s exists). For a second install, give another --name, --env and --dir. To change the existing install, use its folder (--dir) and edit its main.tf. If you lost the folder and the state is in a bucket, write a new main.tf with jobvm init --force --state-bucket BUCKET, and read the plan",
		o.Project, o.Name, o.Name+"-controller")
}

// installExists tells if the project has the service account of the
// controller of the install name.
func installExists(ctx context.Context, api gcpdoctor.API, project, name string) (bool, error) {
	err := api.Get(ctx, "https://iam.googleapis.com/v1/projects/"+project+"/serviceAccounts/"+name+"-controller@"+project+".iam.gserviceaccount.com", &struct{}{})
	if gcpdoctor.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// checkNoMainTF stops jobvm init before a call to Google Cloud when the
// folder has a main.tf.
func (o *initOpts) checkNoMainTF() error {
	p := filepath.Join(o.Dir, "main.tf")
	if _, err := os.Lstat(p); o.Force || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("%s exists; use --force to overwrite the file. To change this install, edit the line in main.tf (for example env, max_vms, max_vcpus or egress). For a second install, give another --dir, --name and --env", p)
}

// writeInstall writes the files of jobvm install. An existing .gitignore
// stays, with the missing lines added: a second run writes main.tf again
// after the user deleted it (the quota text tells to do so), and
// .gitignore is still there. Each other existing file is an error.
func (o *initOpts) writeInstall(files []genFile) error {
	for _, f := range files {
		p := filepath.Join(o.Dir, f.Name)
		fi, err := os.Lstat(p)
		merge := f.Name == ".gitignore" && err == nil && fi.Mode().IsRegular()
		if merge {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f.Body = addLines(string(b), f.Body)
		}
		if err := writeFiles(o.Dir, []genFile{f}, merge); err != nil {
			return err
		}
	}
	return nil
}

// addLines returns old with each line of more that old does not have.
func addLines(old, more string) string {
	have := strings.Split(strings.ReplaceAll(old, "\r\n", "\n"), "\n")
	if old != "" && !strings.HasSuffix(old, "\n") {
		old += "\n"
	}
	for _, l := range strings.Split(strings.TrimSpace(more), "\n") {
		if !slices.Contains(have, l) {
			old += l + "\n"
		}
	}
	return old
}
