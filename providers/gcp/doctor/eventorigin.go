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
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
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
}

// Clause is the part of a Cloud Logging filter, with " AND " before it.
func (o Origin) Clause() string {
	if o.Token == "" {
		return ""
	}
	f := fmt.Sprintf(`jsonPayload.%s=%q`, events.OriginField, o.Token)
	if o.Since.IsZero() {
		return " AND " + f
	}
	return fmt.Sprintf(` AND (%s OR receiveTimestamp<%q)`, f, o.Since.UTC().Format(time.RFC3339))
}

// newOrigin makes an Origin of the two env values.
func newOrigin(token, since string) Origin {
	o := Origin{Token: token}
	o.Since, _ = time.Parse(time.RFC3339, since) // a bad value: each line needs the token
	return o
}

// Origin returns the origin of the install.
func (f *Facts) Origin() Origin { return f.origin }

// ReadOrigin reads the origin from the Cloud Run service of an install
// (run.services.get).
func ReadOrigin(ctx context.Context, api API, project, region, name string) (Origin, error) {
	f := Discover(ctx, api, provider.DoctorOptions{Project: project, Region: region, Name: name})
	return f.Origin(), f.ServiceErr
}

const (
	// originWindow is the time that gcp.event-origin reads.
	originWindow = 24 * time.Hour
	// originMaxLines limits the log lines that the check reads.
	originMaxLines = 200
)

// eventOrigin looks for lines that look like events of this install and
// do not have the origin value.
func (c *Checker) eventOrigin(ctx context.Context) provider.Result {
	o := c.F.Origin()
	if o.Token == "" {
		return skip("no event origin: the module or the service is older than this check")
	}
	now := c.now()
	if o.Since.After(now) {
		return pass("the event origin starts at %s", o.Since.UTC().Format(time.RFC3339))
	}
	install := c.F.Get("JOBVM_INSTALL", c.F.Name)
	since := now.Add(-originWindow)
	base := EventFilter(Origin{}, install, since, "")
	bad, err := ReadLogs(ctx, c.API, c.F.Project, base+fmt.Sprintf(` AND NOT jsonPayload.%s=%q AND receiveTimestamp>=%q`,
		events.OriginField, o.Token, o.Since.UTC().Format(time.RFC3339)), originMaxLines)
	if err != nil {
		return apiErr("read events from Cloud Logging", err)
	}
	if len(bad) == 0 {
		return pass("no false event in 24 h")
	}
	// Real lines of the controller before and after the newest and the
	// oldest entry: then a controller of this version ran at that time, and
	// it did not write the entries. Else an older controller can be the
	// writer: an older image, a late rollout or a rollback of the revision.
	good := base + Origin{Token: o.Token}.Clause()
	for _, limit := range []string{
		fmt.Sprintf(` AND timestamp<=%q`, bad[0].Timestamp.UTC().Format(time.RFC3339Nano)),
		fmt.Sprintf(` AND timestamp>=%q`, bad[len(bad)-1].Timestamp.UTC().Format(time.RFC3339Nano)),
	} {
		es, err := ReadLogs(ctx, c.API, c.F.Project, good+limit, 1)
		if err != nil {
			return apiErr("read events from Cloud Logging", err)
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
		"%s log entries in 24 h look like events of this install, but the controller did not write them", n)
	r.Details = append(r.Details, fmt.Sprintf("the newest one: %s, log %s", bad[0].Timestamp.UTC().Format(time.RFC3339), bad[0].LogName))
	return r
}
