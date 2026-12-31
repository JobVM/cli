// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import "testing"

func TestParseJSONRejectsTrailingDelimiter(t *testing.T) {
	var s Spec
	if _, err := s.ParseJSON([]byte(`{} ]`)); err == nil {
		t.Fatal("expected error for trailing delimiter")
	}
	if _, err := s.ParseJSON([]byte(`{} {}`)); err == nil {
		t.Fatal("expected error for trailing object")
	}
}
