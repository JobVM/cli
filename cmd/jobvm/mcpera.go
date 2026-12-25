// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"slices"
)

// The two forms of MCP (https://modelcontextprotocol.io, "Versioning and
// Compatibility", revision 2026-07-28).
const (
	mcpModern = "2026-07-28"

	metaPrefix     = "io.modelcontextprotocol/"
	metaVersion    = metaPrefix + "protocolVersion"
	metaCaps       = metaPrefix + "clientCapabilities"
	metaServer     = metaPrefix + "serverInfo"
	metaSubscriber = metaPrefix + "subscriptionId"
)

// The error codes of the specification and of the Events extension.
const (
	rpcMissingCapability  = -32021
	rpcUnsupportedVersion = -32022
	rpcNotFound           = -32023
	rpcForbidden          = -32024
	rpcExhausted          = -32025
	rpcUnsupported        = -32026
)

// mcpRequest is what the server knows about the client of one request.
type mcpRequest struct {
	Modern  bool
	Version string
	Exts    map[string]json.RawMessage // the extensions that the client declared
}

func (r mcpRequest) has(ext string) bool { _, ok := r.Exts[ext]; return ok }

// apps tells if the client can show an MCP App.
func (r mcpRequest) apps() bool {
	var c struct {
		MimeTypes []string `json:"mimeTypes"`
	}
	raw, ok := r.Exts[extApps]
	return ok && json.Unmarshal(raw, &c) == nil && slices.Contains(c.MimeTypes, appMime)
}

// at tells if the protocol version of the request is v or newer. The
// versions are dates.
func (r mcpRequest) at(v string) bool { return r.Version >= v }

type clientCaps struct {
	Extensions map[string]json.RawMessage `json:"extensions"`
}

// parseEra tells the form of a request. A request is modern when it has the
// _meta of the revision 2026-07-28. Another request belongs to the session
// that initialize opened.
func (s *mcpServer) parseEra(m rpcMsg) (mcpRequest, *rpcErr) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(m.Params, &p)
	ver, hasVer := p.Meta[metaVersion]
	caps, hasCaps := p.Meta[metaCaps]
	// Only a modern client knows server/discover.
	if !hasVer && !hasCaps && m.Method != "server/discover" || m.Method == "initialize" {
		r := s.legacy
		if r.Version == "" {
			r.Version = mcpVersions[0]
		}
		return r, nil
	}
	r := mcpRequest{Modern: true}
	if json.Unmarshal(ver, &r.Version) != nil || r.Version == "" {
		return r, &rpcErr{Code: rpcInvalidParams, Message: "_meta: want " + metaVersion}
	}
	if r.Version != mcpModern {
		return r, &rpcErr{Code: rpcUnsupportedVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": []string{mcpModern}, "requested": r.Version}}
	}
	var c *clientCaps
	if json.Unmarshal(caps, &c) != nil || c == nil {
		return r, &rpcErr{Code: rpcInvalidParams, Message: "_meta: want " + metaCaps}
	}
	r.Exts = c.Extensions
	return r, nil
}

// The time that a client can keep a result. The lists change only with a new
// version of the CLI, and the client starts that as a new process.
const (
	listTTLms   = 5 * 60 * 1000
	staticTTLms = 60 * 60 * 1000
)

// cached marks a result that the client can keep. A public result has the
// same text for each user.
func cached(v map[string]any, ttl int, scope string) map[string]any {
	v["ttlMs"], v["cacheScope"] = ttl, scope
	return v
}

// modernResult adds the fields that each result of the revision 2026-07-28
// has, and legacyResult removes the ones that an older client does not know.
func (s *mcpServer) modernResult(v map[string]any) map[string]any {
	if v == nil {
		v = map[string]any{}
	}
	if _, ok := v["resultType"]; !ok {
		v["resultType"] = "complete"
	}
	meta, _ := v["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[metaServer] = s.serverInfo()
	v["_meta"] = meta
	return v
}

func legacyResult(v map[string]any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	for _, k := range []string{"ttlMs", "cacheScope", "resultType"} {
		delete(v, k)
	}
	return v
}

func (s *mcpServer) serverInfo() map[string]any {
	return map[string]any{"name": "jobvm", "title": "JobVM", "version": s.Version}
}
