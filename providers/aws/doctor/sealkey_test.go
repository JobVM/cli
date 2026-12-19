// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/aws/doctor"
)

func sealKeyResult(t *testing.T, api *fakeAPI) provider.Result {
	t.Helper()
	d := &doctor.Doctor{API: api}
	_, dep, err := d.Discover(context.Background(), provider.DoctorOptions{Name: "jobvm", Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return runMap(dep)["aws.seal_key"]
}

func TestSealKeyCheck(t *testing.T) {
	const arn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:jobvm/seal-key-AbCdEf"
	on := func() *fakeAPI {
		api := healthyAPI()
		api.fn.Env["JOBVM_AWS_SEAL_KEY_SECRET"] = arn
		return api
	}

	off := healthyAPI()
	delete(off.fn.Env, "JOBVM_AWS_SEAL_KEY_SECRET")
	if r := sealKeyResult(t, off); r.Status != provider.Skip {
		t.Errorf("pull mode off: want SKIP, got %+v", r)
	}

	api := on()
	if r := sealKeyResult(t, api); r.Status != provider.Pass {
		t.Errorf("secret exists: want PASS, got %+v", r)
	}
	if len(api.secretIDs) != 1 || api.secretIDs[0] != arn {
		t.Errorf("secret ids asked = %v", api.secretIDs)
	}

	api = on()
	api.secret = &doctor.SecretInfo{Exists: true, Deleted: true}
	if r := sealKeyResult(t, api); r.Status != provider.Fail {
		t.Errorf("deleted secret: want FAIL, got %+v", r)
	}

	api = on()
	api.secret = &doctor.SecretInfo{}
	if r := sealKeyResult(t, api); r.Status != provider.Fail {
		t.Errorf("missing secret: want FAIL, got %+v", r)
	}

	api = on()
	api.secretErr = errors.New("access denied")
	if r := sealKeyResult(t, api); r.Status != provider.Fail {
		t.Errorf("describe error: want FAIL, got %+v", r)
	}
}
