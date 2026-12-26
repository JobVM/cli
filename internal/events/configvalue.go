// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"strings"
	"unicode/utf8"

	"github.com/jobvm/cli/internal/textcut"
)

// MaxConfigValue is the longest setting value in the state and in
// config.change, in bytes.
const MaxConfigValue = 200

// moreItems is the last item of a list that is not complete.
const moreItems = "..."

// CutConfigValue cuts a setting value to MaxConfigValue bytes. A value with
// commas keeps complete items only: a part of a repository name does not match
// the exclude list of the console, so the console would show it.
func CutConfigValue(v string) string {
	if len(v) <= MaxConfigValue {
		return v
	}
	// The comma of the last item that stays can be the byte behind it.
	if i := strings.LastIndexByte(v[:MaxConfigValue-len(moreItems)], ','); i >= 0 {
		return v[:i+1] + moreItems
	}
	return textcut.Bytes(v, MaxConfigValue)
}

// ConfigList returns the complete items of a list value of config.change. cut
// tells that the setting had more items. An older version cut a value at a
// byte, so the last item of a value with almost MaxConfigValue bytes can be a
// part of a name: it goes too.
func ConfigList(v string) (list string, cut bool) {
	i := strings.LastIndexByte(v, ',')
	if v[i+1:] == moreItems || len(v) > MaxConfigValue-utf8.UTFMax {
		return v[:max(i, 0)], true
	}
	return v, false
}
