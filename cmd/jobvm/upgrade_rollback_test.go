// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// rollbackArgs returns the arguments of the printed rollback command, as a
// shell reads them.
func rollbackArgs(t *testing.T, s string) []string {
	t.Helper()
	for _, l := range strings.Split(s, "\n") {
		c, ok := strings.CutPrefix(l, "Rollback: jobvm upgrade ")
		if !ok {
			continue
		}
		b, err := exec.Command("sh", "-c", "printf '%s\\n' "+c).Output()
		if err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	t.Fatalf("no rollback command in:\n%s", s)
	return nil
}

// TestUpgradeRollbackLine upgrades an install, gives the printed rollback
// command to the parser of the command, and runs it. The main.tf must be
// the same as before the upgrade.
func TestUpgradeRollbackLine(t *testing.T) {
	const (
		repo = "us-central1-docker.pkg.dev/p1/jobvm/controller"
		dig1 = "@sha256:1111111111111111111111111111111111111111111111111111111111111111"
		dig2 = "@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)
	for _, tc := range []struct {
		name, install, folder string
		old, flag             string // the image before, --controller-image of the upgrade
		new                   string // the image after the upgrade
		public                bool   // no controller_image line
	}{
		{name: "tag", old: repo + ":0.1.0", new: repo + ":0.3.0"},
		{name: "tag with v", old: repo + ":v0.1.0", new: repo + ":v0.3.0"},
		{name: "tag with v, both", old: repo + ":v0.1.0", flag: repo + ":v0.3.0", new: repo + ":v0.3.0"},
		{name: "digest", old: repo + dig1, flag: repo + dig2, new: repo + dig2},
		{name: "tag and digest", old: repo + ":v0.1.0" + dig1, flag: repo + ":v0.3.0" + dig2, new: repo + ":v0.3.0" + dig2},
		{name: "public", old: "ghcr.io/jobvm/controller" + dig1, new: "ghcr.io/jobvm/controller" + dig2, public: true},
		{name: "name and folder", install: "ci-test", folder: "it's a ~folder $x", old: repo + ":v0.1.0", new: repo + ":v0.3.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			install := tc.install
			if install == "" {
				install = "jobvm"
			}
			dir := filepath.Join(t.TempDir(), tc.folder)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			main := "module \"jobvm\" {\n  source = \"git::https://github.com/jobvm/terraform-google-jobvm.git?ref=v0.1.0\"\n"
			if !tc.public {
				main += "  controller_image = \"" + tc.old + "\"\n"
			}
			if tc.install != "" {
				main += "  name = \"" + tc.install + "\"\n"
			}
			main += "  jobvm_version = \"0.1.0\"\n}\n"
			path := filepath.Join(dir, "main.tf")
			if err := os.WriteFile(path, []byte(main), 0o644); err != nil {
				t.Fatal(err)
			}
			// run runs the command on an install at version from with image.
			run := func(from, image string, args []string) string {
				t.Helper()
				o, err := parseUpgrade(args, io.Discard)
				if err != nil {
					t.Fatalf("%q: %v", args, err)
				}
				o.Changelog = testChangelog
				f, srv := upgradeFake(t, from, "0.1.0", "0.3.0")
				const svc = "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/"
				m := f.get[svc+"jobvm-controller"].(map[string]any)
				m["name"] = install + "-controller"
				m["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = image
				f.get[svc+install+"-controller"] = m
				// The fake project has a short ID.
				o.c.project = "p1"
				var out bytes.Buffer
				if code, err := runUpgrade(context.Background(), f, srv.Client(), o, &out); err != nil || code != 0 {
					t.Fatalf("%q: exit %d %v:\n%s", args, code, err, out.String())
				}
				return strings.ReplaceAll(out.String(), "--project p1 ", "--project project-1 ")
			}
			args := []string{"--project", "project-1", "--region", "us-central1", "--name", install, "--to", "v0.3.0", "--dir", dir}
			if tc.flag != "" {
				args = append(args, "--controller-image", tc.flag)
			}
			back := rollbackArgs(t, run("0.1.0", tc.old, args))
			if b, _ := os.ReadFile(path); !strings.Contains(string(b), "ref=v0.3.0") || (!tc.public && !strings.Contains(string(b), tc.new)) {
				t.Fatalf("the upgrade did not change main.tf:\n%s", b)
			}
			run("0.3.0", tc.new, back)
			if b, _ := os.ReadFile(path); string(b) != main {
				t.Errorf("after %q, main.tf is\n%s\nwant\n%s", back, b, main)
			}
		})
	}
}

// Without --dir, the line has no --dir. A public image is not in the line:
// the module version pins it.
func TestUpgradeRollbackLineShort(t *testing.T) {
	f, srv := upgradeFake(t, "0.1.0", "0.1.0", "0.3.0")
	const svc = "https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"
	f.get[svc].(map[string]any)["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "ghcr.io/jobvm/controller:v0.1.0"
	var out bytes.Buffer
	if _, err := runUpgrade(context.Background(), f, srv.Client(), upOpts("0.3.0"), &out); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(rollbackArgs(t, out.String()), " "), "--project p1 --region us-central1 --to 0.1.0 --allow-downgrade"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestRollbackCommandBack: after a rollback, the way back is an upgrade.
func TestRollbackCommandBack(t *testing.T) {
	for _, down := range []bool{false, true} {
		got := rollbackCommand(&upgradePlan{From: "1.4.0", Public: true, Down: down}, upgradeOpts{}, "--project p1")
		if !strings.Contains(got, "--to 1.4.0") || strings.Contains(got, "--allow-downgrade") == down {
			t.Errorf("Down %v: %q", down, got)
		}
	}
}
