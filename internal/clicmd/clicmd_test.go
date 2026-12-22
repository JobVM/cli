// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package clicmd

import (
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

func TestText(t *testing.T) {
	std := Install{Project: "acme-ci", Region: "us-central1", Name: "jobvm"}
	second := Install{Project: "acme-ci", Region: "europe-west4", Name: "ci-two"}
	const f2 = "--project acme-ci --region europe-west4 --name ci-two"
	for _, tc := range []struct {
		name, in, want string
		i              Install
	}{
		{"defaults", "run jobvm quota plan", "run jobvm quota plan --project acme-ci", std},
		{"the user gave the defaults", "run jobvm quota plan", "run jobvm quota plan --project acme-ci --region us-central1 --name jobvm",
			Install{Project: "acme-ci", Region: "us-central1", Name: "jobvm", RegionGiven: true, NameGiven: true}},
		{"second install", "run jobvm doctor --stage deployed and do the fix", "run jobvm doctor " + f2 + " --stage deployed and do the fix", second},
		{"two commands", "read it (jobvm control status), then run jobvm control set-mode active --reason TEXT",
			"read it (jobvm control status " + f2 + "), then run jobvm control set-mode active " + f2 + " --reason TEXT", second},
		{"end of a sentence", "run jobvm quota plan. JobVM tries again", "run jobvm quota plan " + f2 + ". JobVM tries again", second},
		{"placeholders", "jobvm logs --project PROJECT JOB_ID; check NAT", "jobvm logs --region europe-west4 --name ci-two --project acme-ci JOB_ID; check NAT", second},
		{"flags that are there stay", "jobvm quota request --project other --region us-east1 (shows the plan)",
			"jobvm quota request --name ci-two --project other --region us-east1 (shows the plan)", second},
		{"the flags of the next command do not count", "jobvm quota plan; jobvm doctor --project acme-ci",
			"jobvm quota plan --project acme-ci; jobvm doctor --project acme-ci", std},
		{"the ID comes before the flags", "\"jobvm optimize show ID\" prints it", "\"jobvm optimize show ID --project acme-ci\" prints it", std},
		{"code marks", "run `jobvm quota`, or wait", "run `jobvm quota --project acme-ci`, or wait", std},
		{"a header", "jobvm doctor: check an install", "jobvm doctor: check an install", second},
		{"prose", "jobvm doctor cannot see it; jobvm cost uses the estimates", "jobvm doctor cannot see it; jobvm cost uses the estimates", second},
		{"other commands", "jobvm init, jobvm install, jobvm version, cmd/jobvm doctor", "jobvm init, jobvm install, jobvm version, cmd/jobvm doctor", second},
		{"set-mode without a mode", "with jobvm control set-mode.", "with jobvm control set-mode.", second},
		{"no project known", "run jobvm quota plan", "run jobvm quota plan", Install{}},
		{"a name for a shell", "jobvm usage", "jobvm usage --project acme-ci --name 'a b'", Install{Project: "acme-ci", Name: "a b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.i.Text(tc.in)
			if got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
			if again := tc.i.Text(got); again != got {
				t.Errorf("the second pass changes the text: %s", again)
			}
		})
	}
}

// The fix gets the flags. A detail gets them only when it is a command:
// another detail can be a log line, and it stays as it was.
func TestReport(t *testing.T) {
	i := Install{Project: "acme-ci", Name: "ci-two"}
	line := `10:00 "run jobvm doctor"`
	in := core.Report{Result: provider.Result{Fix: "run jobvm usage", Details: []string{line, "jobvm cost --billing-table a.b.c"}}}
	out := i.Reports([]core.Report{in})[0]
	if out.Fix != "run jobvm usage --project acme-ci --name ci-two" || out.Details[0] != line ||
		out.Details[1] != "jobvm cost --project acme-ci --name ci-two --billing-table a.b.c" {
		t.Errorf("%+v", out)
	}
	if in.Details[1] != "jobvm cost --billing-table a.b.c" {
		t.Error("the input changed")
	}
}
