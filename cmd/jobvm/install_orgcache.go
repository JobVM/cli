// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/github"
)

// orgCacheURL tells how to turn on the JobVM cache for an organization.
var orgCacheURL = docsurl.URL("docs/cache.md#organization-runners")

// ownerType is the type of a GitHub account: "Organization", "User", or ""
// when GitHub gives no answer. It sends no token: the type is public. Tests
// replace it.
var ownerType = func(ctx context.Context, h github.Host, owner string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var u struct {
		Type string `json:"type"`
	}
	if _, err := cliGH(h).Get(ctx, "", "/users/"+url.PathEscape(owner), &u); err != nil {
		return ""
	}
	return u.Type
}

var reNoCache = regexp.MustCompile(`(?m)^[ \t]*enable_cache[ \t]*=[ \t]*false\b`)

// orgCacheHint tells the owner of an organization that the JobVM cache is
// off, and where to read about the two settings. "": no hint: a personal
// account, or main.tf already has the choice.
func (i *installer) orgCacheHint(ctx context.Context) string {
	b, _ := os.ReadFile(filepath.Join(i.o.Dir, "main.tf"))
	block := moduleBlock(string(b))
	if scope := tfAttrOf(block, "runner_scope"); scope.Set && scope.Value != "auto" && scope.Value != "org" ||
		tfAttrOf(block, "org_scope_cache").Set || reNoCache.MatchString(block) {
		return ""
	}
	h, err := cliHost(tfAttrOf(block, "github_host").Value)
	if err != nil {
		return ""
	}
	who := ""
	switch t := ownerType(ctx, h, i.o.Owner); {
	case strings.EqualFold(t, "Organization"):
		who = i.o.Owner + " is an organization, so the JobVM cache is off."
	case t == "":
		who = "If " + i.o.Owner + " is an organization, the JobVM cache is off."
	default:
		return ""
	}
	return who + " Jobs use the cache of GitHub. To turn the JobVM cache on, choose a setting: " + orgCacheURL
}
