// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package dbprice

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestModel(t *testing.T) {
	r, ok := For("us-central1")
	if !ok {
		t.Fatal("no price in us-central1")
	}
	for _, n := range []int{100, 1000, 10_000, 100_000} {
		w, rd := Day(n)
		lo, hi := r.Month(n), 0.0
		for _, x := range rates {
			hi = max(hi, x.Month(n))
		}
		t.Logf("%d jobs a day: %d writes, %d reads, %.2f USD, highest %.2f USD", n, w, rd, lo, hi)
		if n == 1000 && (lo < 0.05 || lo > 1) {
			t.Errorf("1,000 jobs a day cost %.2f USD in 30 days", lo)
		}
	}
	hi := 0.0
	for _, x := range rates {
		hi = max(hi, x.MaxMonth(100_000))
	}
	t.Logf("the limit of 100,000 writes: %.2f USD, highest %.2f USD", r.MaxMonth(100_000), hi)
	if m := r.MaxMonth(100_000); m < 4 || m > 6 {
		t.Errorf("the limit costs %.2f USD", m)
	}
}

// TestTerraformRegions: Terraform makes a database only in a region of the
// price data. The apply of an install in another region must not fail.
func TestTerraformRegions(t *testing.T) {
	b, err := os.ReadFile("../../../../terraform/console_database.tf")
	if err != nil {
		t.Skip(err)
	}
	_, s, _ := strings.Cut(string(b), "console_database_regions = [")
	s, _, _ = strings.Cut(s, "]")
	got := regexp.MustCompile(`[a-z0-9-]+`).FindAllString(s, -1)
	want := Regions()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("console_database_regions = %v\nwant %v", got, want)
	}
}

// TestTerraformAPIWait: a new Firestore API refuses the database for some
// minutes, so the database waits for time_sleep.firestore_api. A Terraform test
// cannot read depends_on.
func TestTerraformAPIWait(t *testing.T) {
	b, err := os.ReadFile("../../../../terraform/console_database.tf")
	if err != nil {
		t.Skip(err)
	}
	_, s, _ := strings.Cut(string(b), `resource "google_firestore_database" "console" {`)
	s, _, _ = strings.Cut(s, "\n}")
	if !regexp.MustCompile(`depends_on\s*=.*time_sleep\.firestore_api`).MatchString(s) {
		t.Errorf("the database does not wait for the API:\n%s", s)
	}
}
