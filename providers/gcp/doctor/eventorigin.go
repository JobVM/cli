// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The origin of a controller log line (docs/events.md, "Origin of an
// event").
//
// The runner account has roles/logging.logWriter. Job code can use it to
// write a log entry with each field of a decision event, also the
// resource type and the service name of the controller. Cloud Logging
// does not tell who wrote an entry. So the controller puts a random value
// in each event and each cost line (events.OriginField), and the readers
// ask for it. The runner account can write log entries, but it cannot
// read them, so it does not know the value.

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/provider"
)

// The env names of the origin value and of its start time (RFC 3339).
// Terraform sets them (terraform/events.tf). The name has TOKEN, so
// config.change and the state bucket never hold the value.
const (
	OriginEnv      = events.OriginEnv
	OriginSinceEnv = "JOBVM_EVENT_ORIGIN_SINCE"
)

// Origin selects the log lines that the controller of an install wrote.
// The zero value selects all lines (an install of an older module).
type Origin struct {
	// Token is the value of the field events.OriginField.
	Token string
	// Since: a line that Cloud Logging received before this time needs no
	// value. The lines of an older controller have none. The writer of an
	// entry cannot set the receive time. Zero: each line needs the value.
	Since time.Time
	// earlier has the settings of the earlier revisions, oldest first
	// (Facts.Origin). A new value has a new start time. Without the
	// earlier values, each line from before it counts, also a false one.
	earlier []originSetting
}

// originSetting is the origin env of one or more revisions in sequence.
type originSetting struct {
	token string // empty: the controller writes no value
	since time.Time
	from  time.Time // the creation of the first of these revisions
}

// originPart selects the lines with a value, or all lines when token is
// empty, that Cloud Logging received from from (included) to until (not
// included). A zero time is no limit.
type originPart struct {
	token       string
	from, until time.Time
}

// filter is the part as a Cloud Logging filter.
func (p originPart) filter() string {
	var and []string
	if p.token != "" {
		and = append(and, fmt.Sprintf(`jsonPayload.%s=%q`, events.OriginField, p.token))
	}
	if !p.from.IsZero() {
		and = append(and, fmt.Sprintf(`receiveTimestamp>=%q`, p.from.UTC().Format(time.RFC3339)))
	}
	if !p.until.IsZero() {
		and = append(and, fmt.Sprintf(`receiveTimestamp<%q`, p.until.UTC().Format(time.RFC3339)))
	}
	if len(and) == 1 {
		return and[0]
	}
	return "(" + strings.Join(and, " AND ") + ")"
}

// has is the test of filter for an entry that is here already.
func (p originPart) has(e LogEntry) bool {
	if p.token != "" && p.token != e.origin {
		return false
	}
	if p.from.IsZero() && p.until.IsZero() {
		return true
	}
	at := e.ReceiveTime
	return !at.IsZero() && !at.Before(p.from.Truncate(time.Second)) && (p.until.IsZero() || at.Before(p.until))
}

// parts returns the parts that select the lines with a value of the
// controller, and the parts that select the lines of a controller that
// writes no value.
func (o Origin) parts() (values, open []originPart) {
	var ss []originSetting
	for _, s := range append(slices.Clone(o.earlier), originSetting{token: o.Token, since: o.Since}) {
		if n := len(ss); n > 0 && ss[n-1].token == s.token {
			// The same value: only its newest start time counts. A person makes
			// a new one to correct a start time that is too early
			// (docs/events.md).
			ss[n-1].since = s.since
			continue
		}
		ss = append(ss, s)
	}
	values = []originPart{{token: o.Token}}
	needed, from := false, time.Time{} // is a value necessary; else, since when is it not
	for i, s := range ss {
		if s.token == "" {
			if needed {
				needed, from = false, s.from
			}
			continue
		}
		if !needed && s.since.After(from) {
			open = append(open, originPart{from: from, until: s.since})
		}
		needed = true
		if s.token == o.Token {
			continue
		}
		// An earlier value ends at the start time of the next one: a new
		// value can be the answer to a leak.
		for _, next := range ss[i+1:] {
			if next.token != "" {
				if !next.since.IsZero() {
					values = append(values, originPart{token: s.token, until: next.since})
				}
				break
			}
		}
	}
	return values, open
}

// Clause is the part of a Cloud Logging filter, with " AND " before it.
func (o Origin) Clause() string {
	if o.Token == "" {
		return ""
	}
	values, open := o.parts()
	return " AND " + anyOf(append(values, open...))
}

// Wrote tells if the controller of the install wrote e: the test of
// Clause for an entry that is here already. The zero Origin knows nothing
// and gives false.
func (o Origin) Wrote(e LogEntry) bool {
	if o.Token == "" {
		return false
	}
	values, open := o.parts()
	return slices.ContainsFunc(append(values, open...), func(p originPart) bool { return p.has(e) })
}

// Proved tells if e has a value of the controller. Wrote also accepts a
// line with no value from a time when no value was necessary: an older
// controller wrote it, or a VM. The text of such a line gives no next step
// (events.Record.Unchecked).
func (o Origin) Proved(e LogEntry) bool {
	if o.Token == "" {
		return false
	}
	values, _ := o.parts()
	return slices.ContainsFunc(values, func(p originPart) bool { return p.has(e) })
}

// anyOf joins filter parts with OR.
func anyOf(parts []originPart) string {
	if len(parts) == 1 {
		return parts[0].filter()
	}
	var or []string
	for _, p := range parts {
		or = append(or, p.filter())
	}
	return "(" + strings.Join(or, " OR ") + ")"
}

// newOrigin makes an Origin of the two env values.
func newOrigin(token, since string) Origin {
	o := Origin{Token: token}
	o.Since, _ = time.Parse(time.RFC3339, since) // a bad value: each line needs the token
	return o
}

// Origin returns the origin of the install with its earlier values, from
// the revisions of the Cloud Run service (run.revisions.list). It reads
// them one time. With an error, the origin has the present value only.
func (f *Facts) Origin(ctx context.Context, api API) (Origin, error) {
	c := f.origin
	if c == nil {
		return Origin{}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.o.Token == "" || c.read {
		return c.o, nil
	}
	earlier, err := readOriginSettings(ctx, api, f)
	if err != nil {
		return c.o, revisionsErr(f, err)
	}
	c.o.earlier, c.read = earlier, true
	return c.o, nil
}

func revisionsErr(f *Facts, err error) error {
	return fmt.Errorf("list the revisions of the Cloud Run service %s: %w", f.ServiceName(), err)
}

// originCache keeps the origin of an install. Copies of the facts share it.
type originCache struct {
	mu   sync.Mutex
	o    Origin
	read bool // o has the earlier values
}

// originStart is a time before the first module with an origin value. An
// older revision has none, so the read stops there.
var originStart = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

// originMaxSettings limits the length of the filter: Cloud Logging takes
// 20000 characters, and one setting adds at most about 200.
const originMaxSettings = 60

// originMaxPages limits the read: Cloud Run keeps up to 1000 revisions, and a
// page has 100.
const originMaxPages = 20

// readOriginSettings reads the origin env of the revisions, oldest first.
// Terraform destroys the value in a rollback to 1.1.0 and the start time
// with each new value. Cloud Run keeps the env of up to 1000 revisions.
func readOriginSettings(ctx context.Context, api API, f *Facts) ([]originSetting, error) {
	var all []originSetting
	base := fmt.Sprintf("%sprojects/%s/locations/%s/services/%s/revisions?pageSize=100&fields=nextPageToken,revisions(createTime,containers(env(name,value)))",
		runAPI, f.Project, f.Region, f.ServiceName())
	err := pages.Each(originMaxPages, func(tok string) (string, error) {
		u := base
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		var page struct {
			Revisions []struct {
				CreateTime time.Time `json:"createTime"`
				Containers []struct {
					Env []struct{ Name, Value string } `json:"env"`
				} `json:"containers"`
			} `json:"revisions"`
			Next string `json:"nextPageToken"`
		}
		if err := api.Get(ctx, u, &page); err != nil {
			return "", err
		}
		old := false
		for _, r := range page.Revisions {
			var token, since string
			if len(r.Containers) > 0 {
				for _, e := range r.Containers[0].Env {
					switch e.Name {
					case OriginEnv:
						token = strings.TrimSpace(e.Value)
					case OriginSinceEnv:
						since = e.Value
					}
				}
			}
			o := newOrigin(token, since)
			all = append(all, originSetting{token: o.Token, since: o.Since, from: r.CreateTime})
			old = r.CreateTime.Before(originStart) // the list is newest first
		}
		if old {
			return "", nil // the older revisions have no origin
		}
		return page.Next, nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(all, func(a, b originSetting) int { return a.from.Compare(b.from) })
	all = slices.CompactFunc(all, func(a, b originSetting) bool { return a.token == b.token && a.since.Equal(b.since) })
	return all[max(0, len(all)-originMaxSettings):], nil
}

// origin is the origin for the filters of the checks. gcp.event-origin
// reports an error of the read.
func (c *Checker) origin(ctx context.Context) Origin {
	o, _ := c.F.Origin(ctx, c.API)
	return o
}

// ReadOrigin reads the origin from the Cloud Run service of an install
// (run.services.get) and its revisions (run.revisions.list). With an error
// of the revisions, the origin has the present value only.
func ReadOrigin(ctx context.Context, api API, project, region, name string) (Origin, error) {
	// The two reads run at the same time: a person waits for them.
	o := provider.DoctorOptions{Project: project, Region: region, Name: name}
	var earlier []originSetting
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		err = reqwork.Catch("the read of the revisions", func() (e error) {
			earlier, e = readOriginSettings(ctx, api, &Facts{Project: project, Region: region, Name: name})
			return e
		})
	}()
	f := Discover(ctx, api, o)
	<-done
	if f.ServiceErr != nil {
		return Origin{}, f.ServiceErr
	}
	switch {
	case f.origin == nil:
		return Origin{}, nil
	case f.origin.o.Token == "": // no value now: the earlier ones do not count
	case err != nil:
		return f.origin.o, revisionsErr(f, err)
	default:
		f.origin.o.earlier, f.origin.read = earlier, true
	}
	return f.origin.o, nil
}

const (
	// originWindow is the time that gcp.event-origin reads.
	originWindow = 24 * time.Hour
	// originMaxLines limits the log lines that the check reads.
	originMaxLines = 200
)

// originLines is the filter for all lines that look like an event or like
// a cost line of an install since a time.
func originLines(install string, since time.Time) string {
	return fmt.Sprintf(`resource.type="cloud_run_revision" AND ((jsonPayload.jobvm_event>=1 AND jsonPayload.install=%q) OR `+
		`(resource.labels.service_name=(%q OR %q) AND jsonPayload.message=%q)) AND timestamp>=%q`,
		install, install+"-controller", install+"-tasks", cost.LogMessage, since.UTC().Format(time.RFC3339))
}

// eventOrigin looks for lines that look like events or cost lines of this
// install and that the readers ignore.
func (c *Checker) eventOrigin(ctx context.Context) provider.Result {
	o, err := c.F.Origin(ctx, c.API)
	if err != nil {
		return c.apiErr("read the earlier origin values", err)
	}
	if o.Token == "" {
		return skip("no event origin: the module or the service is older than this check")
	}
	now := c.now()
	base := originLines(c.F.Get("JOBVM_INSTALL", c.F.Name), now.Add(-originWindow))
	values, open := o.parts()
	bad, err := ReadLogs(ctx, c.API, c.F.Project, base+" AND NOT "+anyOf(append(values, open...)), originMaxLines)
	if err != nil {
		return c.apiErr("read events from Cloud Logging", err)
	}
	if len(bad) == 0 {
		if o.Since.After(now) {
			return pass("no false event in 24 h; the event origin starts at %s", o.Since.UTC().Format(time.RFC3339))
		}
		return pass("no false event in 24 h")
	}
	// Real lines of the controller before and after the newest and the
	// oldest entry: then a controller of this version ran at that time, and
	// it did not write the entries. Else an older controller can be the
	// writer: an older image, a late rollout or a rollback of the revision.
	good := base + " AND " + anyOf(values)
	for _, limit := range []string{
		fmt.Sprintf(` AND timestamp<=%q`, bad[0].Timestamp.UTC().Format(time.RFC3339Nano)),
		fmt.Sprintf(` AND timestamp>=%q`, bad[len(bad)-1].Timestamp.UTC().Format(time.RFC3339Nano)),
	} {
		es, err := ReadLogs(ctx, c.API, c.F.Project, good+limit, 1)
		if err != nil {
			return c.apiErr("read events from Cloud Logging", err)
		}
		if len(es) == 0 {
			return warn(docsurl.Links("use the controller image of the module release or a newer one, on all traffic (controller_image; docs/upgrade.md). After a rollout, this WARN stops in 24 h. If the image is correct, read the entries (docs/events.md, Origin of an event)"),
				"log entries in 24 h have no origin value, and an older controller can be their writer: the event reports, the insights and the egress e-mail do not see them")
		}
	}
	n := fmt.Sprint(len(bad))
	if len(bad) >= originMaxLines {
		n += " or more"
	}
	r := warn(docsurl.Links("read the entries and find the job that wrote them (docs/events.md, Origin of an event); the reports ignore them"),
		"%s log entries in 24 h look like events or cost lines of this install, but the controller did not write them", n)
	r.Details = append(r.Details, fmt.Sprintf("the newest one: %s, log %s", bad[0].Timestamp.UTC().Format(time.RFC3339), bad[0].LogName))
	return r
}
