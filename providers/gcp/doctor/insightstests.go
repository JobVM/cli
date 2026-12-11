// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"

	"github.com/jobvm/cli/provider"
)

// insightsTestsPrivacy is the privacy note of the check.
const insightsTestsPrivacy = "test names, suites and test file paths can show internal product names: " +
	"anyone with read access to the insights dataset can read them (they stay in this project; the events have counts only)"

// insightsTests shows the state of the opt-in copy of the test results
// to BigQuery (Terraform insights_tests, env JOBVM_INSIGHTS_TESTS;
// docs/design/insights-data-2026-11.md part 12). The check never fails:
// the setting is a choice. The load state is in the events tests.load.
func (c *Checker) insightsTests(_ context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	if c.F.Get("JOBVM_INSIGHTS_TESTS", "false") != "true" {
		return pass("off (default): the test names stay in tests.json of the profiles bucket; " +
			"BigQuery has the test counts of each job only (job_facts)")
	}
	if !strings.HasPrefix(c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""), "gs://") {
		return warn("set ebpf_profiles_bucket = true, or insights_tests = false",
			"on, but the install has no profiles bucket: there are no test results to load")
	}
	table := c.F.Get("JOBVM_INSIGHTS_TESTS_TABLE", "")
	if strings.Count(table, ".") != 2 {
		return warn("apply the Terraform module again (insights_tests needs insights = true)",
			"on, but JOBVM_INSIGHTS_TESTS_TABLE is not PROJECT.DATASET.TABLE: the load is off")
	}
	return pass("on: once an hour the controller loads the failed and the 50 slowest tests of each job to %s "+
		"(views test_facts, test_slowest, test_flaky, test_trend; events tests.load). Privacy: %s", table, insightsTestsPrivacy)
}
