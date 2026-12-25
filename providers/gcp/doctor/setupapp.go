// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/setup"
)

// SetupApp is a GitHub App of the install, without its keys.
type SetupApp struct {
	Slug, Owner string
	ID          int64
}

// appSecret is the env of the controller that has the App secret.
const appSecret = "JOBVM_GITHUB_APP"

// NewestAppVersion returns the number of the newest version of the GitHub
// App secret. It reads metadata only, never the value. Version 1 of a new
// install is an empty value that Terraform writes.
func NewestAppVersion(ctx context.Context, api API, f *Facts) (int, error) {
	ref, ok := f.Secrets[appSecret]
	if !ok {
		return 0, errors.New("the controller has no GitHub App secret")
	}
	var out struct {
		Versions []struct {
			Name string `json:"name"`
		} `json:"versions"`
	}
	if err := api.Get(ctx, secretsAPI+f.secretPath(ref)+"/versions?pageSize=100", &out); err != nil {
		return 0, err
	}
	newest := 0
	for _, v := range out.Versions {
		n, err := strconv.Atoi(lastPart(v.Name))
		if err != nil {
			return 0, errors.New("the secret has a version with no number")
		}
		newest = max(newest, n)
	}
	if newest == 0 {
		return 0, errors.New("the GitHub App secret has no version")
	}
	return newest, nil
}

// SetupApps reads the GitHub Apps of the install. The keys stay in this
// function. An error never holds a part of the value.
func SetupApps(ctx context.Context, api API, f *Facts) ([]SetupApp, error) {
	ref, ok := f.Secrets[appSecret]
	if !ok {
		return nil, errors.New("the controller has no GitHub App secret")
	}
	v, err := accessSecret(ctx, api, f.secretPath(ref), "latest")
	if err != nil {
		return nil, err
	}
	apps, err := setup.ParseAppConfigs(v)
	if err != nil {
		return nil, errors.New("the GitHub App secret has a value that JobVM cannot read")
	}
	var out []SetupApp
	for _, a := range apps {
		out = append(out, SetupApp{Slug: a.Slug, Owner: a.Owner, ID: a.AppID})
	}
	return out, nil
}

// FirstStart returns the newest job start of a repository since a time. ok is
// false when no job started. It only reads the log.
func FirstStart(ctx context.Context, api API, f *Facts, repo string, since time.Time) (events.Record, bool, error) {
	o, err := f.Origin(ctx, api)
	if err != nil {
		return events.Record{}, false, err
	}
	filter := EventFilter(o, f.Name, since, string(events.RunnerStarted)) + fmt.Sprintf(` AND jsonPayload.repo=%q`, repo)
	es, err := ReadLogs(ctx, api, f.Project, filter, 1)
	if err != nil || len(es) == 0 {
		return events.Record{}, false, err
	}
	r, ok := events.FromFields(es[0].Timestamp, es[0].JSONPayload)
	return r, ok, nil
}
