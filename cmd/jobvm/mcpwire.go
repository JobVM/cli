// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/events"
)

// eventKeep are the details of the events that the event types read.
var eventKeep = []string{"id", "rule", "saving_usd_30d", "limit_kind"}

// newMCPExt makes the extensions of a session: the skills and the app of the
// CLI, the doctor with the flags of the session, and the events of the log
// of the controller. all: --extensions.
func newMCPExt(c common, exclude []string, api *consoleAPI, all bool) (*mcpExt, error) {
	sk, err := loadSkills(skillsFS)
	if err != nil {
		return nil, err
	}
	e := &mcpExt{Skills: sk, Doctor: doctorViaCLI(c, exclude), All: all, Exclude: exclude}
	if c.provider == "gcp" { // the log of a home lab is on its server
		var one sync.Mutex // the read of the event origin is not for two reads at the same time
		c := c
		c.repos = nil // --repo is for the doctor; an event type has its own argument
		e.Events = &eventServer{Exclude: exclude, Read: func(ctx context.Context, since time.Time, names string, max int) ([]events.Record, error) {
			one.Lock()
			defer one.Unlock()
			return eventSource(ctx, c, since, names, max, eventKeep...)
		}}
		if api != nil {
			a := *api
			a.Exclude = exclude
			e.Events.Checks = a.checks
		}
	}
	return e, nil
}

// checks reads the last run of the checks of the console.
func (c *consoleAPI) checks(ctx context.Context) ([]checkState, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	q, err := consoleapi.ChecksSpec.ParseJSON([]byte(`{"status":"all"}`))
	if err != nil {
		return nil, err
	}
	env, err := c.feature(ctx, consoleapi.ChecksSpec, q, "mcp")
	if err != nil {
		return nil, err
	}
	var d struct {
		Checks []checkState `json:"checks"`
	}
	err = json.Unmarshal(env.Data, &d)
	return d.Checks, err
}
