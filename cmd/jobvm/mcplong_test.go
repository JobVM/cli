// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestMCPLongMessage: a message over the limit gets a JSON-RPC error, and
// the server then serves the next message.
func TestMCPLongMessage(t *testing.T) {
	s := &mcpServer{Version: "test", Call: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("not used")
	}}
	long := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"x":"` + strings.Repeat("a", maxMessage) + `"}}`
	var out strings.Builder
	err := s.Serve(context.Background(), strings.NewReader(long+"\n"+`{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n"), &out)
	if err != nil {
		t.Errorf("the session ended: %v", err)
	}
	if !strings.Contains(out.String(), `"error"`) || !strings.Contains(out.String(), `"id":2`) {
		t.Errorf("answers %q", out.String())
	}
}
