// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// testdata/install-plans has the changes of real plans of the full
// module: the state of a release (made with mock providers), then
// "tofu plan" of the module of this version. Only the values that the
// plan check reads are in the files. The files with no version in the name
// have only the changes that delete and the controller service:
//   - ok-taint-, ok-first- and untaint-: a tainted resource. ok-first- has
//     no controller service in the state (a first apply that failed).
//   - ok-off- and refuse-off-: a part of the install that is turned off.
func TestFullModulePlans(t *testing.T) {
	files, err := filepath.Glob("testdata/install-plans/*.json")
	if err != nil || len(files) < 40 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	upgrades := 0
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			p, err := parsePlan(b)
			if err != nil || len(p.Changes) == 0 {
				t.Fatalf("%d changes, %v", len(p.Changes), err)
			}
			// The project has the install of the state, and no other one.
			api := newFakeAPI()
			var _ gcpdoctor.API = api
			for _, n := range []string{"jobvm", "ci-a"} {
				api.get["https://iam.googleapis.com/v1/projects/jobvm-fake-project/serviceAccounts/"+n+"-controller@"] = map[string]any{"email": n}
			}
			err = (&initOpts{Dir: "ci", IaC: "tofu"}).checkPlanOwner(context.Background(), api, p)
			next, refused := isRefused(err)
			switch name := filepath.Base(f); {
			case strings.HasPrefix(name, "upgrade-"):
				upgrades++
				if err != nil {
					t.Errorf("a false stop: %v", err)
				}
			case strings.HasPrefix(name, "ok-"):
				if err != nil {
					t.Errorf("a false stop: %v", err)
				}
			case strings.HasPrefix(name, "untaint-"):
				if !refused || !strings.Contains(next, "tofu -chdir=ci untaint ") {
					t.Errorf("%v\n%s", err, next)
				}
			case strings.HasPrefix(name, "refuse-off-"), strings.HasPrefix(name, "refuse-ta"):
				if !refused || !strings.Contains(err.Error(), "this plan destroys") {
					t.Errorf("%v\n%s", err, next)
				}
			case strings.HasPrefix(name, "env-"):
				if err != nil || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], `from "production" to "test"`) {
					t.Errorf("%v, notes %q", err, p.Notes)
				}
			default:
				if !refused || !strings.Contains(err.Error(), `is the state of the install "jobvm" in the project jobvm-fake-project (us-central1)`) || !strings.Contains(next, "tofu -chdir=ci apply") {
					t.Errorf("%v\n%s", err, next)
				}
			}
			var raw any
			if json.Unmarshal(b, &raw) != nil || bytes.Contains(b, []byte("secret_data")) {
				t.Error("the file must be JSON with no secret value")
			}
		})
	}
	if upgrades < 6 {
		t.Errorf("only %d upgrade plans", upgrades)
	}
}
