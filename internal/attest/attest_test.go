// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package attest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"
)

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func testJob() Job {
	return Job{Owner: "octo-org", Repo: "app", JobID: 123, RunID: 456, RunAttempt: 2, JobName: "build",
		Workflow: "ci", HeadSHA: strings.Repeat("ab", 20), HeadBranch: "main", VM: "jobvm-123",
		Zone: "europe-west1-b", Machine: "c4-standard-4", Image: "projects/p/global/images/i", Isolation: "strict",
		Started:  time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		Finished: time.Date(2026, 11, 28, 10, 4, 12, 0, time.UTC), ControllerVersion: "0.7.0",
		Parts: []string{"flows", "exec-trace", "inventory"}}
}

const flows = `{"step":"1","exe":"git","host":"github.com","addr":"140.82.112.3","port":443,"result":"ok"}
{"step":"1","exe":"git","host":"GitHub.com.","addr":"140.82.112.3","port":443,"result":"ok"}
{"step":"2","exe":"npm","host":"registry.npmjs.org","addr":"::ffff:104.16.1.1","port":443,"result":"failed"}
{"step":"2","exe":"curl","host":"","addr":"203.0.113.9","port":8080,"result":"ok"}
{"step":"2","exe":"x","host":"bad host;rm","addr":"not-an-ip","port":443}
{"step":"2","exe":"x","host":"a.example","addr":"1.2.3.4","port":0}
{"cut":true,"dropped":4}
`

// The statement has the job facts of the controller, the digests of the
// files, the process count and the checked network destinations.
func TestBuild(t *testing.T) {
	exec := gz(t, "{\"pid\":1}\n{\"pid\":2}\n{\"pid\":3}\n")
	in := Input{Folder: "gs://b/jobs/2026-11-28/jobvm-123/", Files: map[string][]byte{
		FileExec: exec, FileNet: gz(t, flows), FileInventory: gz(t, "{}"), FileProfile: []byte(`{"v":1}`),
		FileSubjects: []byte(strings.Repeat("0", 64) + "  dist/app.tar.gz\n" + strings.Repeat("1", 64) + " *dist/app.zip\nnot a line\n"),
	}}
	st, err := Build(testJob(), in)
	if err != nil {
		t.Fatal(err)
	}
	if st.Type != StatementType || st.PredicateType != PredicateType {
		t.Errorf("types %q %q", st.Type, st.PredicateType)
	}
	if len(st.Subject) != 2 || st.Subject[0].Name != "dist/app.tar.gz" || st.Subject[1].Name != "dist/app.zip" ||
		st.Subject[1].Digest["sha256"] != strings.Repeat("1", 64) {
		t.Errorf("subjects %+v", st.Subject)
	}
	p := st.Predicate
	if p.JobVM.SubjectSource != "subjects.txt" || p.JobVM.SubjectsDropped != 1 {
		t.Errorf("subject source %q dropped %d", p.JobVM.SubjectSource, p.JobVM.SubjectsDropped)
	}
	if p.MonitoredProcess.Event != "https://github.com/octo-org/app/actions/runs/456/job/123" ||
		p.MonitoredProcess.HostID != HostGitHub || p.MonitoredProcess.Type != BuildTypeGHA {
		t.Errorf("monitored process %+v", p.MonitoredProcess)
	}
	if len(p.MonitorLog.Process) != 1 {
		t.Fatalf("process %+v", p.MonitorLog.Process)
	}
	pr := p.MonitorLog.Process[0]
	if pr.Digest["sha256"] != sum(exec) || pr.URI != "gs://b/jobs/2026-11-28/jobvm-123/exec.jsonl.gz" || pr.Annotations["processes"] != 3 {
		t.Errorf("exec %+v", pr)
	}
	want := []Network{
		{IP: "203.0.113.9", Port: 8080, Protocol: "tcp", Connections: 1},
		{Hostname: "github.com", IP: "140.82.112.3", Port: 443, Protocol: "tcp", Connections: 2},
		{Hostname: "registry.npmjs.org", IP: "104.16.1.1", Port: 443, Protocol: "tcp", Connections: 1, Failed: 1},
	}
	if g, _ := json.Marshal(p.MonitorLog.Network); string(g) != mustJSON(t, want) {
		t.Errorf("network\n%s\nwant\n%s", g, mustJSON(t, want))
	}
	if p.JobVM.VM.Isolation != "strict" || p.JobVM.Job.Repository != "octo-org/app" || p.JobVM.Job.HeadSHA != strings.Repeat("ab", 20) {
		t.Errorf("jobvm %+v", p.JobVM)
	}
	if len(p.JobVM.Files) != 4 || p.JobVM.Files[0].Name != FileNet || p.JobVM.Files[3].Name != FileSubjects {
		t.Errorf("files %+v", p.JobVM.Files)
	}
	if p.Metadata == nil || p.Metadata.BuildStartedOn != "2026-11-28T10:00:00Z" {
		t.Errorf("metadata %+v", p.Metadata)
	}
	if parts := p.Monitor.TracePolicy["parts"].([]string); strings.Join(parts, ",") != "exec-trace,flows,inventory" {
		t.Errorf("parts %v", parts)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Without subjects, the subject is the job with the exec tree hash, else
// the digest of the report. Without both files: ErrNoFiles.
func TestBuildJobSubject(t *testing.T) {
	j := testJob()
	j.Isolation = "STANDARD-or-anything"
	exec := gz(t, "{}\n")
	st, err := Build(j, Input{Files: map[string][]byte{FileExec: exec}})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Subject) != 1 || st.Subject[0].Name != j.URL() || st.Subject[0].Digest["sha256"] != sum(exec) ||
		st.Predicate.JobVM.SubjectSource != "job" || st.Predicate.JobVM.VM.Isolation != "standard" {
		t.Errorf("%+v %+v", st.Subject, st.Predicate.JobVM)
	}
	prof := []byte(`{"v":1}`)
	st, err = Build(j, Input{Files: map[string][]byte{FileProfile: prof, FileSubjects: []byte("junk\n")}})
	if err != nil || st.Subject[0].Digest["sha256"] != sum(prof) || st.Predicate.MonitorLog.Process != nil {
		t.Errorf("%v %+v", err, st)
	}
	if _, err := Build(j, Input{Files: map[string][]byte{FileNet: gz(t, flows)}}); !errors.Is(err, ErrNoFiles) {
		t.Errorf("no exec and no report: %v", err)
	}
	bad := testJob()
	bad.Owner = "../x"
	if _, err := Build(bad, Input{Files: map[string][]byte{FileExec: exec}}); err == nil {
		t.Error("a bad owner: no error")
	}
}

func TestParseSubjects(t *testing.T) {
	h := strings.Repeat("a", 64)
	var b strings.Builder
	for i := 0; i < MaxSubjects+5; i++ {
		b.WriteString(h[:63] + string("0123456789abcdef"[i%16]) + "  f" + strings.Repeat("x", i%3) + "\n")
	}
	subs, dropped := ParseSubjects([]byte(b.String()))
	// 16 digests x 3 names = 48 distinct pairs; the rest are duplicates.
	if len(subs) != 48 || dropped != 0 {
		t.Errorf("%d subjects, %d dropped", len(subs), dropped)
	}
	for in, n := range map[string]int{
		h + "  ok\n" + h + "  ctl\x01x\n" + strings.ToUpper(h) + "  up\n" + h + "  " + strings.Repeat("n", 300) + "\n": 1,
		"": 0,
	} {
		if subs, _ := ParseSubjects([]byte(in)); len(subs) != n {
			t.Errorf("%q: %d subjects, want %d", in, len(subs), n)
		}
	}
	if subs, dropped := ParseSubjects(bytes.Repeat([]byte(h+"  x\n"), MaxSubjectsBytes/67+1)); subs != nil || dropped == 0 {
		t.Errorf("a too large file: %d subjects", len(subs))
	}
	many := ""
	for i := 0; i < MaxSubjects+3; i++ {
		many += h + "  f" + strings.Repeat("y", i) + "\n"
	}
	if len(many) <= MaxSubjectsBytes {
		if subs, dropped := ParseSubjects([]byte(many)); len(subs) != MaxSubjects || dropped != 3 {
			t.Errorf("limit: %d subjects, %d dropped", len(subs), dropped)
		}
	}
}

func TestParseFlowsLimit(t *testing.T) {
	var b strings.Builder
	for i := 0; i < MaxNetwork+7; i++ {
		b.WriteString(`{"host":"h` + string(rune('a'+i%26)) + `.example","addr":"10.0.0.1","port":` + jsonInt(1000+i) + "}\n")
	}
	net, dropped, err := ParseFlows(gz(t, b.String()))
	if err != nil || len(net) != MaxNetwork || dropped != 7 {
		t.Errorf("%d entries, %d dropped, %v", len(net), dropped, err)
	}
	if _, _, err := ParseFlows([]byte("not gzip")); err == nil {
		t.Error("not gzip: no error")
	}
}

func jsonInt(i int) string { b, _ := json.Marshal(i); return string(b) }

// testSigner signs with a local key.
type testSigner struct {
	key crypto.Signer
}

func (s testSigner) KeyID() string { return "test-key" }

func (s testSigner) SignDigest(_ context.Context, d []byte) ([]byte, error) {
	return s.key.Sign(rand.Reader, d, crypto.SHA256)
}

func pubPEM(t *testing.T, pub crypto.PublicKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// A signed envelope verifies with its public key (ECDSA and RSA), and
// not with another key or after a change.
func TestSignVerify(t *testing.T) {
	st, err := Build(testJob(), Input{Files: map[string][]byte{FileExec: gz(t, "{}\n")}})
	if err != nil {
		t.Fatal(err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for name, key := range map[string]crypto.Signer{"ecdsa": ec, "rsa": rk} {
		t.Run(name, func(t *testing.T) {
			env, err := Sign(context.Background(), testSigner{key}, st)
			if err != nil {
				t.Fatal(err)
			}
			if len(env.Signatures) != 1 || env.Signatures[0].KeyID != "" || env.PayloadType != PayloadType {
				t.Fatalf("%+v", env)
			}
			pub, err := ParsePublicKey(pubPEM(t, key.Public()))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Verify(env, pub)
			if err != nil {
				t.Fatal(err)
			}
			if got.Predicate.JobVM.Job.ID != 123 || got.Subject[0].Digest["sha256"] != st.Subject[0].Digest["sha256"] {
				t.Errorf("%+v", got)
			}
			if _, err := Verify(env, &other.PublicKey); !errors.Is(err, ErrBadSignature) {
				t.Errorf("another key: %v", err)
			}
			// A changed payload does not verify.
			p, _ := base64.StdEncoding.DecodeString(env.Payload)
			bad := env
			bad.Payload = base64.StdEncoding.EncodeToString(bytes.Replace(p, []byte(`"strict"`), []byte(`"strikt"`), 1))
			if _, err := Verify(bad, pub); !errors.Is(err, ErrBadSignature) {
				t.Errorf("a changed payload: %v", err)
			}
			bad = env
			bad.PayloadType = "text/plain"
			if _, err := Verify(bad, pub); err == nil {
				t.Error("a bad payload type: no error")
			}
		})
	}
	env, err := Sign(context.Background(), DryRun{}, st)
	if err != nil || len(env.Signatures) != 0 {
		t.Fatalf("dry run: %v %+v", err, env)
	}
	if _, err := Verify(env, &ec.PublicKey); !errors.Is(err, ErrUnsigned) {
		t.Errorf("dry run verify: %v", err)
	}
	if b, _ := json.Marshal(env); !strings.Contains(string(b), `"signatures":[]`) {
		t.Errorf("a dry-run envelope must have an empty signature list: %s", b)
	}
}

// PAE is the encoding of the DSSE specification.
func TestPAE(t *testing.T) {
	if got := string(PAE("http://example.com/HelloWorld", []byte("hello world"))); got != "DSSEv1 29 http://example.com/HelloWorld 11 hello world" {
		t.Errorf("%q", got)
	}
	if got := string(PAE(PayloadType, []byte("{}"))); got != "DSSEv1 28 application/vnd.in-toto+json 2 {}" {
		t.Errorf("%q", got)
	}
}
