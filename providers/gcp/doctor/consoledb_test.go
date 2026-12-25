// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestConsoleDatabaseCheck(t *testing.T) {
	srv := statusServer(t, 200)
	const id = "gcp.console-database"
	want(t, runCheck(t, checker(t, healthy(srv.URL), srv, nil), id), provider.Skip, "no console database")
	want(t, runCheck(t, checker(t, healthy(srv.URL, map[string]any{"name": "JOBVM_CONSOLE_DB", "value": "sqlite:///data/console.db"}), srv, nil), id), provider.Skip, `"sqlite"`)

	f := healthy(srv.URL, map[string]any{"name": "JOBVM_CONSOLE_DB", "value": "firestore://my-project/jobvm-console"},
		map[string]any{"name": "JOBVM_CONSOLE_DB_DAILY_WRITES", "value": "1000"})
	db := firestoreAPI + "projects/my-project/databases/jobvm-console"
	c := checker(t, f, srv, nil)
	now := c.now().UTC()
	prefix := provider.ConsoleDBPrefix("", proj, reg, "")
	created := now.Add(-time.Hour)
	set := func(writes, reads, state string) provider.Result {
		f.set("GET", db, map[string]any{"locationId": "us-central1", "createTime": created.Format(time.RFC3339)})
		f.set("GET", db+"/documents/sums/"+prefix+":use:"+now.Format(time.DateOnly), map[string]any{"fields": map[string]any{
			"n_writes": map[string]any{"integerValue": writes}, "n_reads": map[string]any{"integerValue": reads}}})
		f.set("GET", db+"/documents/items/"+prefix+":state", map[string]any{"fields": map[string]any{
			"v": map[string]any{"bytesValue": base64.StdEncoding.EncodeToString([]byte(state))}}})
		return runCheck(t, checker(t, f, srv, nil), id)
	}
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	good := `{"from":"` + at(48*time.Hour) + `","closed":"` + at(time.Hour) + `","filled":true}`
	r := set("100", "300", good)
	want(t, r, provider.Pass, "today 100 of 1000 writes and 300 of 2000 reads (15%)")
	want(t, r, provider.Pass, "complete from")
	want(t, set("100", "1700", good), provider.Warn, "85% of the limit")
	want(t, set("1", "1", `{}`), provider.Warn, "no data yet")
	want(t, set("1", "1", strings.Replace(good, at(time.Hour), at(5*time.Hour), 1)), provider.Warn, "the newest complete hour")
	want(t, set("1", "1", strings.Replace(good, `"filled"`, `"gap":"`+at(time.Hour)+`","filled"`, 1)), provider.Warn, "some jobs are missing")
	want(t, set("1", "1", strings.Replace(good, `"filled"`, `"gapfrom":"`+at(26*time.Hour)+`","gap":"`+at(time.Hour)+`","filled"`, 1)), provider.Warn, "missing since "+now.Add(-26*time.Hour).Format("2006-01-02 15:04"))
	want(t, set("1", "1", strings.Replace(good, `"filled"`, `"alive":"`+at(20*time.Minute)+`","filled"`, 1)), provider.Warn, "the janitor did not run since")
	want(t, set("1", "1", strings.Replace(good, `"filled"`, `"alive":"`+at(11*time.Minute)+`","filled"`, 1)), provider.Pass, "complete from")
	want(t, set("1", "1", strings.Replace(good, `"filled"`, `"error":"x","filled"`, 1)), provider.Warn, "had an error")
	want(t, set("1", "1", `{"closed":"`+at(time.Hour)+`"}`), provider.Pass, "the first day is not ready yet")

	// The first minutes of a new database: its role can need some minutes.
	created = now.Add(-5 * time.Minute)
	r = set("0", "0", `{}`)
	want(t, r, provider.Warn, "can need some minutes")
	if w := now.Add(11 * time.Minute).Format("15:04"); !strings.Contains(r.Fix, w) {
		t.Errorf("the fix has no time %s: %s", w, r.Fix)
	}
	want(t, set("1", "1", good), provider.Pass, "complete from")
	created = now.Add(-17 * time.Minute)
	want(t, set("0", "0", `{}`), provider.Warn, "no data yet: the pages read the logs")
}
