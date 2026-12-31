// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
)

const (
	// maxCalls is the number of modern requests that run at the same time.
	// The next ones wait. The streams do not count.
	maxCalls = 16
	// maxStreams is the number of open streams.
	maxStreams = 32
)

// endGrace is the time that the running requests have after the client
// closed the input. Tests change it.
var endGrace = 5 * time.Second

// send writes one message. The first write error ends the session.
func (s *mcpServer) send(v any) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.werr == nil {
		s.werr = s.enc.Encode(v)
	}
	return s.werr
}

func (s *mcpServer) notify(method string, params map[string]any) {
	_ = s.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (s *mcpServer) answer(id json.RawMessage, res map[string]any, rerr *rpcErr) error {
	o := rpcOut{JSONRPC: "2.0", ID: id, Error: rerr}
	if rerr == nil {
		o.Result = res
	}
	return s.send(o)
}

// flight are the modern requests that run.
type flight struct {
	mu      sync.Mutex
	m       map[string]*call
	streams int
	wg      sync.WaitGroup
	slots   chan struct{}
}

type call struct {
	cancel context.CancelFunc
	quiet  bool // the client cancelled it: no more message
	stream bool
}

// Serve reads messages from in and writes the answers to out until in
// ends or ctx is done.
func (s *mcpServer) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.enc, s.werr = json.NewEncoder(out), nil
	base, stop := context.WithCancel(ctx)
	s.base = base
	fl := &flight{m: map[string]*call{}, slots: make(chan struct{}, maxCalls)}
	defer func() {
		// The streams end now, and the other requests get a short time.
		fl.mu.Lock()
		for _, c := range fl.m {
			if c.stream {
				c.cancel()
			}
		}
		fl.mu.Unlock()
		t := time.AfterFunc(endGrace, stop)
		fl.wg.Wait()
		t.Stop()
		stop()
	}()
	null := json.RawMessage("null")
	rd := bufio.NewReaderSize(in, 64<<10)
	for {
		line, long, err := readMessage(rd)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var m rpcMsg
		trimmed := bytes.TrimSpace(line)
		switch {
		case long:
			err = s.answer(null, nil, &rpcErr{Code: rpcInvalidRequest, Message: fmt.Sprintf("the message is larger than %d bytes", maxMessage)})
		case len(trimmed) == 0:
		case trimmed[0] != '{':
			if json.Valid(trimmed) {
				err = s.answer(null, nil, &rpcErr{Code: rpcInvalidRequest, Message: "invalid request"})
			} else {
				err = s.answer(null, nil, &rpcErr{Code: rpcParse, Message: "parse error"})
			}
		case json.Unmarshal(trimmed, &m) != nil:
			err = s.answer(null, nil, &rpcErr{Code: rpcParse, Message: "parse error"})
		case len(m.ID) == 0:
			if m.JSONRPC != "2.0" {
				err = s.answer(null, nil, &rpcErr{Code: rpcInvalidRequest, Message: "jsonrpc must be 2.0"})
			} else {
				s.notified(fl, m) // no answer
			}
		case string(bytes.TrimSpace(m.ID)) == "null":
			err = s.answer(null, nil, &rpcErr{Code: rpcInvalidRequest, Message: "id must not be null"})
		default:
			err = s.request(ctx, fl, m)
		}
		if err != nil {
			return err
		}
	}
}

// notified handles a notification of the client.
func (s *mcpServer) notified(fl *flight, m rpcMsg) {
	if m.Method != "notifications/cancelled" {
		return
	}
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	key, ok := canonicalID(p.RequestID)
	if !ok {
		return
	}
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if c := fl.m[key]; c != nil {
		c.quiet = true
		c.cancel()
	}
}

// canonicalID returns a normalized key for a valid JSON-RPC request ID
// (a string or a whole number). Equivalent encodings such as "\u0061" and "a",
// or 0 and -0, map to the same key.
func canonicalID(id json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return "", false
	}
	if trimmed[0] == '"' {
		var v string
		if json.Unmarshal(trimmed, &v) == nil {
			return "s:" + v, true
		}
		return "", false
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err == nil {
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

// validID: a request ID is a text or a whole number.
func validID(id json.RawMessage) bool {
	_, ok := canonicalID(id)
	return ok
}

// request answers one request: a legacy one now, a modern one in its own
// goroutine.
func (s *mcpServer) request(ctx context.Context, fl *flight, m rpcMsg) error {
	if m.JSONRPC != "2.0" {
		return s.answer(m.ID, nil, &rpcErr{Code: rpcInvalidRequest, Message: "jsonrpc must be 2.0"})
	}
	r, rerr := s.parseEra(m)
	if rerr != nil {
		return s.answer(m.ID, nil, rerr)
	}
	if !r.Modern {
		res, rerr := s.handle(ctx, r, m)
		return s.answer(m.ID, legacyResult(res), rerr)
	}
	key, ok := canonicalID(m.ID)
	if !ok {
		return s.answer(json.RawMessage("null"), nil, &rpcErr{Code: rpcInvalidRequest, Message: "id: want a text or a whole number"})
	}
	cctx, cancel := context.WithCancel(s.base)
	run, isStream := s.stream(r, m)
	c := &call{cancel: cancel, stream: isStream}
	fl.mu.Lock()
	switch {
	case fl.m[key] != nil:
		rerr = &rpcErr{Code: rpcInvalidRequest, Message: "a request with this id is still open"}
	case isStream && fl.streams >= maxStreams:
		rerr = &rpcErr{Code: rpcExhausted, Message: "too many open streams", Data: map[string]any{"limit": "subscriptions", "max": maxStreams}}
	default:
		fl.m[key] = c
		if isStream {
			fl.streams++
		}
	}
	fl.mu.Unlock()
	if rerr != nil {
		cancel()
		return s.answer(m.ID, nil, rerr)
	}
	fl.wg.Add(1)
	go func() {
		defer fl.wg.Done()
		defer cancel()
		var res map[string]any
		var rerr *rpcErr
		if isStream {
			res, rerr = run(cctx)
		} else {
			select {
			case fl.slots <- struct{}{}:
				res, rerr = s.handle(cctx, r, m)
				<-fl.slots
			case <-cctx.Done():
				rerr = &rpcErr{Code: rpcInternal, Message: "the server ends"}
			}
		}
		fl.mu.Lock()
		delete(fl.m, key)
		if isStream {
			fl.streams--
		}
		quiet := c.quiet
		fl.mu.Unlock()
		if !quiet {
			_ = s.answer(m.ID, s.modernResult(res), rerr)
		}
	}()
	return nil
}

// stream returns the function of a request that stays open.
func (s *mcpServer) stream(r mcpRequest, m rpcMsg) (func(context.Context) (map[string]any, *rpcErr), bool) {
	switch {
	case m.Method == "subscriptions/listen":
		return func(ctx context.Context) (map[string]any, *rpcErr) { return s.listen(ctx, r, m) }, true
	case m.Method == "events/stream" && s.Ext != nil && s.Ext.Events != nil:
		return func(ctx context.Context) (map[string]any, *rpcErr) { return s.Ext.Events.stream(ctx, s.notify, m) }, true
	}
	return nil, false
}

// toolWait is the time in which a tool call can wait for the read quota of
// Cloud Logging. Many clients stop a call after 60 seconds with an error that
// has no cause. The call ends sooner with the text of core.ErrReadQuota.
const toolWait = 45 * time.Second

// handle answers one request of any form. The caller adds or removes the
// fields of the form.
func (s *mcpServer) handle(ctx context.Context, r mcpRequest, m rpcMsg) (map[string]any, *rpcErr) {
	noMethod := &rpcErr{Code: rpcNoMethod, Message: "method not found: " + m.Method}
	switch m.Method {
	case "initialize":
		return s.initialize(m), nil
	case "server/discover":
		return cached(map[string]any{"supportedVersions": []string{mcpModern}, "capabilities": s.capabilities(r),
			"instructions": s.instructions(r)}, listTTLms, "private"), nil
	case "ping":
		if r.Modern { // the revision 2026-07-28 removed it
			return nil, noMethod
		}
		return map[string]any{}, nil
	case "tools/list":
		var tools []map[string]any
		for _, t := range s.tools(r) {
			tools = append(tools, t.wire(r))
		}
		// Private: the list depends on the flags of this session.
		return cached(map[string]any{"tools": tools}, listTTLms, "private"), nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil || p.Name == "" {
			return nil, &rpcErr{Code: rpcInvalidParams, Message: "params: want name and arguments"}
		}
		run := func(c context.Context) (map[string]any, *rpcErr) { return s.callTool(c, r, p.Name, p.Arguments) }
		if s.Ext != nil && r.Modern && r.has(extTasks) && s.readOnly(r, p.Name) {
			// The client gets a task after taskGrace, so the tool can wait longer.
			return s.runOrTask(ctx, func(c context.Context) (map[string]any, *rpcErr) { return run(withQuotaNote(c)) })
		}
		return run(core.WithWaitEnd(withQuotaNote(ctx), toolWait))
	}
	if s.Ext != nil {
		if res, rerr, ok := s.handleExt(ctx, r, m); ok {
			return res, rerr
		}
	}
	return nil, noMethod
}

// initialize opens a legacy session.
func (s *mcpServer) initialize(m rpcMsg) map[string]any {
	var p struct {
		ProtocolVersion string     `json:"protocolVersion"`
		Capabilities    clientCaps `json:"capabilities"`
	}
	_ = json.Unmarshal(m.Params, &p)
	r := mcpRequest{Version: mcpVersions[0], Exts: p.Capabilities.Extensions}
	if slices.Contains(mcpVersions, p.ProtocolVersion) {
		r.Version = p.ProtocolVersion
	}
	s.legacy = r
	info := s.serverInfo()
	if !s.legacyExt(r) {
		// The answer that the clients got before the extensions.
		info = map[string]any{"name": "jobvm-optimize", "version": s.Version}
	}
	return map[string]any{"protocolVersion": r.Version, "capabilities": s.capabilities(r), "serverInfo": info, "instructions": s.instructions(r)}
}

// legacyExt tells if a legacy client gets a part of the extensions: with
// --extensions, or when it declared MCP Apps in initialize. The other
// extensions need the revision 2026-07-28.
func (s *mcpServer) legacyExt(r mcpRequest) bool {
	return s.Ext != nil && (s.Ext.All || r.apps())
}

func (s *mcpServer) capabilities(r mcpRequest) map[string]any {
	c := map[string]any{"tools": map[string]any{"listChanged": false}}
	if s.Ext == nil || !r.Modern && !s.legacyExt(r) {
		return c
	}
	c["resources"] = map[string]any{"listChanged": false, "subscribe": false}
	ext := map[string]any{}
	if r.Modern || r.apps() {
		ext[extApps] = map[string]any{"mimeTypes": []string{appMime}}
	}
	if r.Modern || s.Ext.All {
		ext[extSkills] = map[string]any{"directoryRead": false}
	}
	if r.Modern {
		ext[extTasks] = map[string]any{}
		if s.Ext.Events != nil {
			ext[extEvents] = map[string]any{"listChanged": false}
		}
	}
	c["extensions"] = ext
	return c
}

func (s *mcpServer) instructions(r mcpRequest) string {
	var b strings.Builder
	b.WriteString(instructions(s.Scope))
	if s.Ext != nil && (r.Modern || s.Ext.All) {
		b.WriteString(extInstructions)
	}
	return b.String()
}

// listen is subscriptions/listen: the client asks for notifications. The
// lists of this server do not change while it runs, so the only
// notifications are the ones of the tasks.
func (s *mcpServer) listen(ctx context.Context, r mcpRequest, m rpcMsg) (map[string]any, *rpcErr) {
	var p struct {
		Notifications *struct {
			TaskIDs []string `json:"taskIds"`
		} `json:"notifications"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.Notifications == nil {
		return nil, &rpcErr{Code: rpcInvalidParams, Message: "params: want notifications"}
	}
	agreed := map[string]any{}
	type taskSub struct {
		id string
		t  *mcpTask
	}
	var subs []taskSub
	var ids []string
	if len(p.Notifications.TaskIDs) > 0 && s.Ext != nil {
		if !r.has(extTasks) {
			return nil, missingCapability(extTasks)
		}
		for _, id := range p.Notifications.TaskIDs {
			if slices.Contains(ids, id) {
				continue
			}
			if t := s.tasks.find(id); t != nil {
				ids = append(ids, id)
				subs = append(subs, taskSub{id: id, t: t})
			}
		}
		if len(ids) > 0 {
			agreed["taskIds"] = ids
		}
	}
	meta := map[string]any{metaSubscriber: m.ID}
	s.notify("notifications/subscriptions/acknowledged", map[string]any{"_meta": meta, "notifications": agreed})
	var wg sync.WaitGroup
	for _, sub := range subs {
		wg.Go(func() {
			select {
			case <-sub.t.done:
				if v, ok := s.tasks.view(sub.id); ok {
					v["_meta"] = meta
					s.notify("notifications/tasks", v)
				}
			case <-ctx.Done():
			}
		})
	}
	<-ctx.Done()
	wg.Wait()
	return map[string]any{"_meta": map[string]any{metaSubscriber: m.ID}}, nil
}

func missingCapability(ext string) *rpcErr {
	return &rpcErr{Code: rpcMissingCapability, Message: "Missing required client capability",
		Data: map[string]any{"requiredCapabilities": map[string]any{"extensions": map[string]any{ext: map[string]any{}}}}}
}
