// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/provider"
)

// slowState takes 50 ms for each read, as a bucket does.
type slowState struct {
	provider.MemState
	fail string // the key with a read error
}

func (s *slowState) Get(ctx context.Context, key string) ([]byte, string, error) {
	time.Sleep(50 * time.Millisecond)
	if key == s.fail {
		return nil, "", errors.New("no permission")
	}
	return s.MemState.Get(ctx, key)
}

// History reads its records together: 30 reads one after the other took
// 2.2 s on the Telemetry page.
func TestHistoryReadsTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &slowState{}
		for seq := int64(7); seq <= 36; seq++ {
			b, _ := json.Marshal(Record{Seq: seq})
			if err := st.Put(t.Context(), HistoryKey("production", seq), b, ""); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		h, err := History(t.Context(), st, "production")
		if took := time.Since(start); took > 200*time.Millisecond {
			t.Errorf("the read of %d records took %s", HistorySize, took)
		}
		if err != nil || len(h) != HistorySize || h[0].Seq != 36 || h[HistorySize-1].Seq != 7 {
			t.Fatalf("%d records: %v", len(h), err)
		}
		// One read error is an error: the page must not show a list with a hole.
		st.fail = HistoryKey("production", 20)
		if h, err := History(t.Context(), st, "production"); err == nil || h != nil {
			t.Errorf("a read error gives %d records, %v", len(h), err)
		}
	})
}
