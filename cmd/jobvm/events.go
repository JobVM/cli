// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/cost"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/textcut"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// eventSource reads the decision events of an install, newest first. keep
// names the details that the caller uses; none: all details.
// Tests replace it.
var eventSource = func(ctx context.Context, c common, since time.Time, event string, max int, keep ...string) ([]events.Record, error) {
	if c.provider != "gcp" {
		return nil, fmt.Errorf("events supports the gcp provider; on a home lab, read the controller journal (jobvm_event lines)")
	}
	client := c.client
	if client == nil {
		client = newClient(ctx, c)
	}
	api, err := client()
	if err != nil {
		return nil, err
	}
	origin := sync.OnceValue(func() gcpdoctor.Origin { return readOrigin(ctx, api, c) })
	go origin()
	return gcpdoctor.ReadRepoEventsFast(ctx, api, origin, c.project, c.name, since, event, c.repos, c.andNoRepo, c.partOK, max, keep...)
}

// newClient makes one client for the reads of a command. A client counts its
// reads of Cloud Logging, so two clients would use the read quota two times.
func newClient(ctx context.Context, c common) func() (*gcpdoctor.HTTPAPI, error) {
	return sync.OnceValues(func() (*gcpdoctor.HTTPAPI, error) { return gcpdoctor.NewHTTPAPI(ctx, c.project) })
}

// readOrigin reads the event origin of the install. With no right to
// read the Cloud Run service, it prints a note: the report then counts
// each entry that looks like a line of the controller. A command with
// several reads (jobvm timeline) reads it and prints the note one time.
func readOrigin(ctx context.Context, api gcpdoctor.API, c common) gcpdoctor.Origin {
	key := [3]string{c.project, c.region, c.name}
	originsMu.Lock() // two reads at the same time read it one time
	defer originsMu.Unlock()
	if o, ok := origins[key]; ok {
		return o
	}
	o, err := gcpdoctor.ReadOrigin(ctx, api, c.project, c.region, c.name)
	switch {
	case err != nil && o.Token != "":
		fmt.Fprintf(stderr, "Note: cannot read the earlier origin values of the log lines (needs roles/run.viewer). "+
			"The report does not check who wrote the lines from before %s: %v\n", o.Since.UTC().Format(time.RFC3339), err)
	case err != nil:
		fmt.Fprintf(stderr, "Note: cannot read the Cloud Run service %s-controller in %s (needs roles/run.viewer and the --region of the install). "+
			"The report does not check who wrote each log line: %v\n", c.name, c.region, err)
	}
	origins[key] = o
	return o
}

// origins has the results of readOrigin: project, region and name.
var (
	originsMu sync.Mutex
	origins   = map[[3]string]gcpdoctor.Origin{}
)

var eventsUsage = docsurl.Links(`usage: jobvm events --project P [--name jobvm] [--since 24h] [--event NAME] [--repo owner/name] [--list N] [--json]

  The decision events of the controller (docs/events.md): the counts per
  event and reason, and with --list the newest N events. It reads Cloud
  Logging with your credentials (roles/logging.viewer).
`)

// eventsReport is the JSON output of jobvm events.
type eventsReport struct {
	Install   string          `json:"install"`
	Since     time.Time       `json:"since"`
	Event     string          `json:"event,omitempty"`
	Repos     []string        `json:"repos,omitempty"`
	Read      int             `json:"events_read"`
	Truncated bool            `json:"truncated"`
	Counts    []events.Count  `json:"counts"`
	Events    []events.Record `json:"events,omitempty"`
	// NoRepo counts the events with no repository, for each name. A report
	// with --repo leaves them out.
	NoRepo map[string]int `json:"events_with_no_repo,omitempty"`
	// Oldest is the time of the oldest event of a truncated read.
	Oldest time.Time `json:"oldest_read,omitzero"`
}

// allRead is the number of all events of the read.
func (r eventsReport) allRead() int {
	n := r.Read
	for _, k := range r.NoRepo {
		n += k
	}
	return n
}

// eventsWait is the longest wait for the read quota without --max.
const eventsWait = 10 * time.Second

// eventsCmd is "jobvm events".
func eventsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, eventsUsage) }
	var c common
	c.bind(fs)
	since := fs.String("since", "24h", "period: days (7d) or a duration (36h)")
	event := fs.String("event", "", "only this event name, for example vm.deleted")
	list := fs.Int("list", 0, "also print the newest N events")
	asJSON := fs.Bool("json", false, "print JSON")
	max := fs.Int("max", 50000, "the most events to read")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	d, err := cost.ParseSince(*since)
	if err != nil {
		return 2, err
	}
	if *event != "" && !events.Known(*event) {
		return 2, fmt.Errorf(docsurl.Links("--event %q: not an event name (see docs/events.md)"), *event)
	}
	if *list < 0 || *max < 1 {
		return 2, fmt.Errorf("--list must be 0 or more, --max 1 or more")
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	from := time.Now().Add(-d)
	c.andNoRepo = len(c.repos) > 0
	keep := []string{"none"} // the counts need no details
	if *list > 0 {
		keep = nil
	}
	whole := false // the user asks for a number of events, so the command waits for them
	fs.Visit(func(f *flag.Flag) { whole = whole || f.Name == "max" })
	if !whole {
		// A day of a busy install is more than one minute of the read quota.
		// The newest events after some seconds are better than all of them, or an
		// error, after two minutes.
		ctx, c.partOK = core.WithShortWait(ctx, eventsWait), true
	}
	rs, cut, err := readEvents(ctx, c, from, *event, *max, keep...)
	if err != nil {
		return 1, err
	}
	var oldest time.Time // of all events of the read, also of those with no repository
	if n := len(rs); cut && n > 0 {
		oldest = rs[n-1].Time
	}
	var noRepo map[string]int
	if c.andNoRepo {
		rs, noRepo = splitNoRepo(rs)
	}
	rep := eventsReport{Oldest: oldest, NoRepo: noRepo, Install: c.name, Since: from.UTC().Truncate(time.Second), Event: *event, Repos: c.repos, Read: len(rs),
		Truncated: cut, Counts: events.Summarize(rs)}
	if *list > 0 {
		rep.Events = rs[:min(*list, len(rs))]
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(rep)
	}
	printEvents(out, rep)
	return 0, nil
}

func printEvents(out io.Writer, rep eventsReport) {
	fmt.Fprintf(out, "Decision events of install %s%s since %s: %d\n", rep.Install, ofRepos(rep.Repos), rep.Since.Format(time.RFC3339), rep.Read)
	if rep.Truncated {
		since := ""
		if !rep.Oldest.IsZero() {
			since = ", from " + rep.Oldest.UTC().Format("2006-01-02 15:04") + " UTC"
		}
		fmt.Fprintf(out, "Note: the read stopped at %d events (the newest%s). Older events are not in the counts; use a shorter --since or --event NAME. For more events, --max N waits for the read limit of Cloud Logging (about 45,000 events in one minute).\n", rep.allRead(), since)
	}
	if len(rep.NoRepo) > 0 {
		fmt.Fprintln(out, noRepoText(rep.NoRepo))
	}
	if rep.Read == 0 && len(rep.Repos) > 0 {
		fmt.Fprintln(out, noDataOf(cmp.Or(rep.Event, "event"), rep.Repos))
		return
	}
	if rep.Read == 0 {
		fmt.Fprintln(out, "No events. Check that the controller has decision events (the release after 0.1.0) and that --name is the install name.")
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "EVENT\tREASON\tCOUNT")
	for _, c := range rep.Counts {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", c.Event, c.Reason, c.N)
	}
	tw.Flush()
	if len(rep.Events) == 0 {
		return
	}
	fmt.Fprintln(out)
	tw = texttable.New(out, 0)
	fmt.Fprintln(tw, "TIME (UTC)\tEVENT\tREASON\tJOB\tREPO\tRUNNER OR VM\tTRACE")
	for _, r := range rep.Events {
		who := r.VM
		if who == "" {
			who = r.Runner
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Time.UTC().Format("2006-01-02 15:04:05"), r.Event, r.Reason,
			dash(r.JobID), dash(r.Repo), dash(who), dash(r.TraceID))
	}
	tw.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return textcut.Printable(s) // a workflow or job name is text of a user
}
