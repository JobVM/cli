// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// StartForm returns the form action and the manifest JSON that start the
// GitHub App manifest flow. The console uses it after its own login, so
// that the setup token never appears in a page. owner is an account
// (organization or user), or empty for the user account that signs in.
// With runner_scope "auto", the permissions follow the account type
// (GET /users/OWNER): organization runners for an organization,
// repository runners for a personal account.
//
// The caller must set the cookies on its answer (http.SetCookie): a new
// setup session and the nonce of the state. The callback needs them
// (F-08 of docs/research/security-review-2026-11-27.md). StartForm
// refuses when the setup page is off (the page mode, the expiry, an App
// that exists).
func (h *Handler) StartForm(ctx context.Context, owner string) (action, manifest string, cookies []*http.Cookie, err error) {
	if why := h.off(); why != "" {
		return "", "", nil, errors.New("setup: " + why)
	}
	if owner != "" && !ownerRE.MatchString(owner) {
		return "", "", nil, errors.New("setup: the owner name is not valid")
	}
	// The same rule as the setup page (F-21 of
	// docs/research/security-review-2026-11-27.md).
	if owner != "" && !h.allowed(owner) {
		return "", "", nil, fmt.Errorf("setup: the account %q is not in allowed_owners (%s)", owner, strings.Join(h.Owners, ", "))
	}
	personal := owner == "" || h.ownerType(ctx, owner) == "User"
	action = h.web() + "/settings/apps/new"
	perms := h.Perms.ForAccount("User")
	if !personal {
		action = h.web() + "/organizations/" + url.PathEscape(owner) + "/settings/apps/new"
		perms = h.Perms.ForAccount("Organization")
	}
	session := h.newSession()
	st, nc := h.newState(session.Value)
	action += "?state=" + url.QueryEscape(st)
	m, err := json.Marshal(h.manifestFor(1, perms))
	return action, string(m), []*http.Cookie{session, nc}, err
}

// IsConfigured tells if a GitHub App exists already.
func (h *Handler) IsConfigured() bool { return h.Configured != nil && h.Configured() }
