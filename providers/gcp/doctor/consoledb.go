// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.console-database: the database of the console is on,
// its use is below the daily limit, and its data is complete.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/dbprice"
)

const (
	firestoreAPI = "https://firestore.googleapis.com/v1/"
	// consoleDBWarn is the part of the daily limit that warns.
	consoleDBWarn = 80
	// consoleDBOld: the close of the hours runs with the janitor. An older
	// first open hour means that it does not work.
	consoleDBOld = 3 * time.Hour
	// consoleDBAlive is the age of the last janitor run after which the pages
	// read the logs (internal/consoledb/alive.go).
	consoleDBAlive = 15 * time.Minute
	// consoleDBStart: in this time after the apply, the controller waits for its
	// new role on the database (internal/consoledb/start.go: 15 minutes after
	// its start, which is some seconds after the change of the service).
	consoleDBStart = 16 * time.Minute
)

var (
	firestoreAddressRE = regexp.MustCompile(`^firestore://([a-z0-9.:-]+)/([a-z][a-z0-9-]{2,61}[a-z0-9])$`)
)

// firestoreDoc is a document of the database. Int64 values are strings.
type firestoreDoc struct {
	Fields map[string]struct {
		Int   string `json:"integerValue"`
		Bytes []byte `json:"bytesValue"`
	} `json:"fields"`
}

// firestoreDoc reads one document. A document that does not exist is empty.
func (c *Checker) firestoreDoc(ctx context.Context, database, collection, key string) (firestoreDoc, error) {
	var d firestoreDoc
	err := c.API.Get(ctx, firestoreAPI+database+"/documents/"+collection+"/"+strings.ReplaceAll(key, "/", ":"), &d)
	if he := (*HTTPError)(nil); errors.As(err, &he) && he.Code == http.StatusNotFound {
		return firestoreDoc{}, nil
	}
	return d, err
}

// consoleDatabase never fails: no job needs the database.
func (c *Checker) consoleDatabase(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	address := c.F.Get("JOBVM_CONSOLE_DB", "")
	if address == "" || address == "none" {
		return skip("no console database (Terraform console_database = \"none\", or the console is off): the pages read the logs")
	}
	m := firestoreAddressRE.FindStringSubmatch(address)
	if m == nil {
		scheme, _, _ := strings.Cut(address, ":")
		return skip("the console database has the backend %q: this check reads only Firestore", scheme)
	}
	name := "projects/" + m[1] + "/databases/" + m[2]
	var db struct {
		Location string    `json:"locationId"`
		Created  time.Time `json:"createTime"`
	}
	if err := c.API.Get(ctx, firestoreAPI+name, &db); err != nil {
		if he := (*HTTPError)(nil); errors.As(err, &he) && he.Code == http.StatusNotFound {
			return warn("run terraform apply: it makes the database again", "the console database %s does not exist: the pages read the logs", m[2])
		}
		return c.consoleDBErr("console database", err)
	}
	now := c.now().UTC()
	prefix := provider.ConsoleDBPrefix(c.F.Get("JOBVM_ENV", ""), c.F.Get("JOBVM_PROJECT", ""), c.F.Get("JOBVM_REGION", ""), c.F.Get("JOBVM_INSTALL", ""))
	use, err := c.firestoreDoc(ctx, name, "sums", prefix+"/use/"+now.Format(time.DateOnly))
	if err != nil {
		return c.consoleDBErr("use of the console database", err)
	}
	item, err := c.firestoreDoc(ctx, name, "items", prefix+"/state")
	if err != nil {
		return c.consoleDBErr("state of the console database", err)
	}
	var st struct {
		From, Closed, Gap, GapFrom, Alive time.Time
		Filled                            bool
		Error                             string
	}
	if b := item.Fields["v"].Bytes; len(b) > 0 {
		if err := json.Unmarshal(b, &st); err != nil {
			return warn("read the controller log with gcloud logging read, and look for \"console database\"", "the state of the console database cannot be read")
		}
	}
	limit, _ := strconv.ParseInt(c.F.Get("JOBVM_CONSOLE_DB_DAILY_WRITES", ""), 10, 64)
	if limit <= 0 {
		limit = 100_000
	}
	number := func(f string) int64 { n, _ := strconv.ParseInt(use.Fields[f].Int, 10, 64); return n }
	writes, reads := number("n_writes"), number("n_reads")
	pct := max(100*writes/limit, 100*reads/(2*limit))
	r := pass("on (%s, %s): today %d of %d writes and %d of %d reads (%d%%)", m[2], db.Location, writes, limit, reads, 2*limit, pct)
	if p, ok := dbprice.For(db.Location); ok {
		r.Reason += fmt.Sprintf(", %.2f USD today; the limit allows about %.2f USD in 30 days", p.Use(writes, reads), p.MaxMonth(limit))
	}
	bad := func(fix, format string, a ...any) provider.Result {
		w := warn(fix, format, a...)
		w.Reason += "; " + r.Reason
		return w
	}
	ready := c.F.Service.Updated
	if db.Created.After(ready) {
		ready = db.Created
	}
	ready = ready.Add(consoleDBStart)
	logs := "read the controller log with gcloud logging read, and look for \"console database\""
	switch {
	case pct >= consoleDBWarn:
		return bad("raise the Terraform variable console_database_daily_writes, or set console_database = \"none\"", "the use of the day is at %d%% of the limit: at 100%% the pages read the logs until the next UTC day", pct)
	case st.From.IsZero() && now.Before(ready):
		return bad("wait until "+ready.UTC().Format("15:04")+" UTC, then run the check again; there is nothing to do before", "the database is new and has no data yet: the role of the controller on it can need some minutes to work, and the controller tries again each minute; the pages read the logs until then")
	case st.Closed.IsZero():
		return bad("wait for the next janitor run (10 minutes after the first start); then "+logs, "the database has no data yet: the pages read the logs")
	case now.Sub(st.Closed) > consoleDBOld:
		return bad(logs+", and at the check gcp.janitor", "the newest complete hour ended at %s UTC", st.Closed.UTC().Format("2006-01-02 15:04"))
	case !st.Gap.IsZero():
		if st.GapFrom.IsZero() {
			st.GapFrom = st.Gap
		}
		return bad("wait for the next janitor runs: they read the missing jobs from the logs", "some jobs are missing since %s UTC: the pages read the logs", st.GapFrom.UTC().Format("2006-01-02 15:04"))
	case !st.Alive.IsZero() && now.Sub(st.Alive) > consoleDBAlive:
		return bad("wait for the next janitor run: it reads the missing jobs from the logs; after 30 minutes, look at the check gcp.janitor", "the janitor did not run since %s UTC, so some jobs can be missing: the pages read the logs", st.Alive.UTC().Format("2006-01-02 15:04"))
	case st.Error != "":
		return bad(logs, "the last fill or check of the data had an error")
	}
	if st.From.IsZero() {
		r.Reason += "; the first day is not ready yet: the pages read the logs until then"
		return r
	}
	r.Reason += "; complete from " + st.From.UTC().Format("2006-01-02 15:04") + " UTC"
	if !st.Filled {
		r.Reason += ", older days follow"
	}
	return r
}

func (c *Checker) consoleDBErr(what string, err error) provider.Result {
	r := c.apiErr(what, err)
	if r.Status == provider.Fail {
		r.Status = provider.Warn
	}
	return r
}
