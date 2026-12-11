// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/workerpoolwire"
	"github.com/jobvm/cli/provider"
)

// stateURL is the fake URL of a state object of the controller.
func stateURL(key string) string {
	return storageAPI + "b/ab/o/" + url.PathEscape("state/"+key+".json")
}

// poolsEnv is a JOBVM_WORKER_POOLS value with inline token hashes.
const poolsEnv = `[{"name":"p1","order":0,"token_sha256":"` +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" +
	`"},{"name":"p2","order":1,"token_sha256_file":"/secrets/p2/hash"}]`

func poolChecker(t *testing.T, env ...map[string]any) (*fakeAPI, *Checker) {
	t.Helper()
	srv := statusServer(t, 200)
	f := healthy(srv.URL, env...)
	return f, checker(t, f, srv, nil)
}

func heartbeatJSON(at time.Time, healthy bool, free int) map[string]any {
	hb := workerpoolwire.HeartbeatRecord{Heartbeat: workerpoolwire.Heartbeat{Worker: "host-1", Slots: 2, SlotsFree: free, Healthy: healthy}, At: at}
	b, _ := json.Marshal(map[string]any{"host-1": hb})
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func TestWorkerPoolsSkip(t *testing.T) {
	_, c := poolChecker(t)
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Skip, "no worker pool")
	_, c = poolChecker(t, envKV("JOBVM_WORKER_POOLS", "[]"))
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Skip, "no worker pool")
}

func TestWorkerPoolsHealthy(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_WORKER_POOLS", poolsEnv), envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("workerpools/production/p1/heartbeat"), heartbeatJSON(now.Add(-12*time.Second), true, 2))
	f.set("GET", stateURL("workerpools/production/p1/offers"), map[string]any{"offers": []any{
		map[string]any{"id": "o1", "pool": "p1", "job_id": 5, "state": "open", "claim_by": now.Add(20 * time.Second)},
		map[string]any{"id": "o2", "pool": "p1", "job_id": 6, "state": "started"},
	}})
	f.set("GET", stateURL("workerpools/production/p2/heartbeat"), heartbeatJSON(now.Add(-3*time.Second), true, 1))
	r := runCheck(t, c, "gcp.worker-pools")
	want(t, r, provider.Pass, "2 pools")
	want(t, r, provider.Pass, "p1: last heartbeat 12s ago, 1 of 1 workers healthy, 1 free slots, offers: 1 open, 0 claimed, 1 started")
	want(t, r, provider.Pass, "p2: last heartbeat 3s ago, 1 of 1 workers healthy, 1 free slots")
	noPoolSecret(t, r)
	// The check only reads.
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("call %s", call)
		}
	}
}

func TestWorkerPoolsNoHealthyWorker(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_WORKER_POOLS", poolsEnv), envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_ENV", "byo"))
	// p1: the last heartbeat is too old. p2: no heartbeat at all.
	f.set("GET", stateURL("workerpools/byo/p1/heartbeat"), heartbeatJSON(now.Add(-5*time.Minute), true, 2))
	r := runCheck(t, c, "gcp.worker-pools")
	want(t, r, provider.Warn, "2 of 2 pools have no healthy worker: p1, p2")
	want(t, r, provider.Warn, "p1: last heartbeat 5m0s ago, 0 of 1 workers healthy, 0 free slots")
	want(t, r, provider.Warn, "p2: no heartbeat")
	if r.Fix == "" {
		t.Error("no fix")
	}
	noPoolSecret(t, r)
	// A worker that reports "not healthy" is not healthy.
	f.set("GET", stateURL("workerpools/byo/p1/heartbeat"), heartbeatJSON(now.Add(-time.Second), false, 2))
	f.set("GET", stateURL("workerpools/byo/p2/heartbeat"), heartbeatJSON(now.Add(-time.Second), true, 0))
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Warn, "1 of 2 pools have no healthy worker: p1")
}

func TestWorkerPoolsErrors(t *testing.T) {
	// No state bucket: the doctor cannot read the state.
	_, c := poolChecker(t, envKV("JOBVM_WORKER_POOLS", poolsEnv))
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Warn, "no JOBVM_STATE_BUCKET")
	// A bad pool list.
	_, c = poolChecker(t, envKV("JOBVM_WORKER_POOLS", `[{"name":"p1","token_sha256":"0123"}]`), envKV("JOBVM_STATE_BUCKET", "ab"))
	r := runCheck(t, c, "gcp.worker-pools")
	want(t, r, provider.Fail, "JOBVM_WORKER_POOLS")
	noPoolSecret(t, r)
	// No permission to read the bucket.
	f, c := poolChecker(t, envKV("JOBVM_WORKER_POOLS", poolsEnv), envKV("JOBVM_STATE_BUCKET", "ab"))
	f.set("GET", stateURL("workerpools/production/p1/heartbeat"), &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Skip, "no permission")
	// A bad state object.
	f.set("GET", stateURL("workerpools/production/p1/heartbeat"), `"not a map"`)
	want(t, runCheck(t, c, "gcp.worker-pools"), provider.Fail, "bad heartbeat record")
}

// noPoolSecret fails when a result has a token hash or a token file path.
func noPoolSecret(t *testing.T, r provider.Result) {
	t.Helper()
	all := r.Reason + " " + r.Fix + " " + strings.Join(r.Details, " ")
	for _, s := range []string{"0123456789abcdef", "/secrets/", "token_sha256"} {
		if strings.Contains(all, s) {
			t.Errorf("the result has %q: %s", s, all)
		}
	}
}

func TestAPIStateReadOnly(t *testing.T) {
	f := newFake()
	st := apiState{API: f, Bucket: "ab", Prefix: "state/"}
	if b, _, err := st.Get(context.Background(), "missing"); err != nil || b != nil {
		t.Errorf("missing: %q %v", b, err)
	}
	if err := st.Put(context.Background(), "k", []byte("{}"), ""); err == nil {
		t.Error("Put must fail")
	}
}
