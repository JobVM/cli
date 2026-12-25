// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	_ "embed"
)

// The MCP App of JobVM: one HTML document with its own style and script. It
// loads nothing and sends nothing to a network address; it talks only to the
// host of the frame (postMessage, MCP Apps 2026-01-26). It draws the view of
// mcpview.go, and each text of a job goes into the page as text.

//go:embed mcpapp/view.html
var appHTML string

const (
	appURI  = "ui://jobvm/view.html"
	appMime = "text/html;profile=mcp-app"
)

// appResource is the app in resources/list.
func appResource() map[string]any {
	return map[string]any{"uri": appURI, "name": "jobvm-view", "title": "JobVM charts and tables",
		"description": "Shows the result of a JobVM tool as charts and tables.", "mimeType": appMime, "size": len(appHTML)}
}

// appContent is the app in resources/read. The empty lists tell the host
// that the page needs no address at all.
func appContent() map[string]any {
	return map[string]any{"uri": appURI, "mimeType": appMime, "text": appHTML,
		"_meta": map[string]any{"ui": map[string]any{"prefersBorder": true,
			"csp": map[string]any{"connectDomains": []string{}, "resourceDomains": []string{}}}}}
}
