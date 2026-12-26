// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jobvm/cli/internal/pages"
)

// InstallationFor returns the App installation ID for an organization or
// user account (repo empty) or for one repository.
func (a *App) InstallationFor(ctx context.Context, owner, repo string) (int64, error) {
	jwt, err := a.JWT()
	if err != nil {
		return 0, err
	}
	c := a.jwtClient(jwt)
	paths := []string{"/orgs/" + url.PathEscape(owner) + "/installation", "/users/" + url.PathEscape(owner) + "/installation"}
	if repo != "" {
		paths = []string{"/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation"}
	}
	var last error
	for _, p := range paths {
		var out struct {
			ID int64 `json:"id"`
		}
		err := c.do(ctx, 0, http.MethodGet, p, nil, &out)
		if err == nil {
			return out.ID, nil
		}
		last = err
		if !IsStatus(err, http.StatusNotFound) {
			break
		}
	}
	return 0, fmt.Errorf("github: no app installation for %s/%s: %w", owner, repo, last)
}

// Installation is one installation of the App on an account.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	TargetType  string     `json:"target_type"` // Organization or User
	SuspendedAt *time.Time `json:"suspended_at"`
}

// maxInstallPages limits the pages of Installations (100 each).
const maxInstallPages = 100

// Installations lists the installations of the App (GET /app/installations,
// JWT auth). With an error, it returns the part that it read. It reads at most
// maxInstallPages pages of 100: for a longer list, the error wraps
// pages.ErrIncomplete.
func (a *App) Installations(ctx context.Context) ([]Installation, error) {
	jwt, err := a.JWT()
	if err != nil {
		return nil, err
	}
	c := a.jwtClient(jwt)
	var all []Installation
	for page := 1; page <= maxInstallPages; page++ {
		var batch []Installation
		if err := c.do(ctx, 0, http.MethodGet, "/app/installations?per_page=100&page="+strconv.Itoa(page), nil, &batch); err != nil {
			return all, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
	return all, fmt.Errorf("%w: more than %d installations of the App", pages.ErrIncomplete, len(all))
}
