// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package attest builds and signs the runtime attestation of a job: an
// in-toto Statement v1 with the predicate runtime-trace v0.2, in a DSSE
// envelope (the design notes).
//
// The controller builds the statement at the job end from two sources:
// the job and VM facts that the controller has (the webhook, the VM
// metadata that the controller wrote), and the per-job files that the VM
// uploaded (the exec trace, the flow file, the inventory, the report and
// the subjects of the job). A value of the VM is not trusted: the
// builder checks each one and puts only digests, counts and checked
// destinations into the statement.
package attest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The type URIs of the statement.
const (
	StatementType = "https://in-toto.io/Statement/v1"
	PredicateType = "https://in-toto.io/attestation/runtime-trace/v0.2"
	MonitorType   = "https://jobvm.dev/attestation/monitor/jobvm-ebpf/v1"
	HostGitHub    = "https://github.com"
	BuildTypeGHA  = "https://actions.github.io/buildtypes/workflow/v1"
)

// The names of the per-job files that the statement uses.
const (
	FileExec      = "exec.jsonl.gz"
	FileNet       = "net.jsonl.gz"
	FileInventory = "inventory.json.gz"
	FileProfile   = "profile.json"
	FileSubjects  = "subjects.txt"
)

// Files are the per-job files in the order of the statement. The reader
// reads at most MaxFileBytes of each.
var Files = []string{FileExec, FileNet, FileInventory, FileProfile, FileSubjects}

// Limits (TM-4, the threat model). The controller reads each
// per-job file into memory to hash it, so each read has the plugin limit
// of that file. The gzip content is read as a stream, never into memory.
const (
	// MaxFileBytes is the read limit of the exec trace (exec.jsonl.gz).
	// The plugin limits the trace to 1,000,000 lines and gives it no size
	// limit of its own; the upload policy allows 64 MiB.
	MaxFileBytes = 64 << 20
	// MaxExecBytes is MaxFileBytes: the name says which file it is for.
	MaxExecBytes = MaxFileBytes
	// MaxRawBytes is the limit of the gzip content of one file. The
	// reader streams it, so this limit costs CPU time, not memory.
	MaxRawBytes = 256 << 20
	// MaxLineBytes is the longest line of a gzip file that the parser
	// reads. A longer line is skipped, so a large line costs no memory.
	MaxLineBytes = 64 << 10
	// MaxFlowKeys is the limit of the distinct destinations that
	// ParseFlows keeps before the sort. The rest counts as dropped.
	MaxFlowKeys = 50_000
	// MaxSubjects is the limit of the subjects of one statement.
	MaxSubjects = 256
	// MaxSubjectsBytes is the size limit of subjects.txt.
	MaxSubjectsBytes = 64 << 10
	// MaxNetwork is the limit of the network entries.
	MaxNetwork = 1000
	// maxName is the limit of a subject name.
	maxName = 256
	// limitMargin is added to a plugin file limit: the plugin writes a
	// marker line after the last line that fits.
	limitMargin = 64 << 10
)

// defaultKiB are the plugin defaults of the file limits (Terraform
// ebpf_file_limits_kib, docs/ebpf.md "Size limits of the per-job files").
var defaultKiB = map[string]int64{"net": 512, "inventory": 256, "profile": 256}

// fileKey maps a per-job file to its key in ebpf_file_limits_kib.
var fileKey = map[string]string{FileNet: "net", FileInventory: "inventory", FileProfile: "profile"}

// ReadLimits returns the read limit of each per-job file in bytes. spec is
// JOBVM_EBPF_FILE_LIMITS ("net=512,profile=256,..." in KiB); a missing
// or bad item has the plugin default. A limit is never more than
// MaxFileBytes plus the margin.
func ReadLimits(spec string) map[string]int64 {
	kib := map[string]int64{}
	for k, v := range defaultKiB {
		kib[k] = v
	}
	for _, it := range strings.Split(spec, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(it), "=")
		if _, known := kib[k]; !ok || !known {
			continue
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 1 && n <= 65536 {
			kib[k] = n
		}
	}
	out := map[string]int64{FileExec: MaxExecBytes, FileSubjects: MaxSubjectsBytes}
	for file, k := range fileKey {
		out[file] = kib[k]<<10 + limitMargin
	}
	return out
}

// Digest is an in-toto DigestSet.
type Digest map[string]string

// Resource is an in-toto ResourceDescriptor (the fields that we use).
type Resource struct {
	Name        string         `json:"name,omitempty"`
	URI         string         `json:"uri,omitempty"`
	Digest      Digest         `json:"digest,omitempty"`
	MediaType   string         `json:"mediaType,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Statement is an in-toto Statement v1 with the runtime-trace predicate.
type Statement struct {
	Type          string     `json:"_type"`
	Subject       []Resource `json:"subject"`
	PredicateType string     `json:"predicateType"`
	Predicate     Predicate  `json:"predicate"`
}

// Predicate is runtime-trace v0.2 with the extra part "jobvm". Consumers
// ignore the fields that they do not know (the in-toto rule).
type Predicate struct {
	Monitor          Monitor          `json:"monitor"`
	MonitoredProcess MonitoredProcess `json:"monitoredProcess"`
	MonitorLog       MonitorLog       `json:"monitorLog"`
	Metadata         *Metadata        `json:"metadata,omitempty"`
	JobVM            JobVMPart        `json:"jobvm"`
}

// Monitor names the eBPF plugin.
type Monitor struct {
	Type        string         `json:"type"`
	TracePolicy map[string]any `json:"tracePolicy,omitempty"`
}

// MonitoredProcess names the GitHub Actions job.
type MonitoredProcess struct {
	HostID string `json:"hostID"`
	Type   string `json:"type"`
	Event  string `json:"event"`
}

// MonitorLog has the exec trace by digest and the network destinations.
type MonitorLog struct {
	Process []Resource `json:"process,omitempty"`
	Network []Network  `json:"network,omitempty"`
}

// Network is one destination: the recommended fields of v0.2 and the
// counts of the flow file.
type Network struct {
	Hostname    string `json:"hostname,omitempty"`
	IP          string `json:"ip,omitempty"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Connections int    `json:"connections"`
	Failed      int    `json:"failed,omitempty"`
}

// Metadata has the start and end of the job.
type Metadata struct {
	BuildStartedOn  string `json:"buildStartedOn,omitempty"`
	BuildFinishedOn string `json:"buildFinishedOn,omitempty"`
}

// JobVMPart has the facts of the controller and the other files.
type JobVMPart struct {
	Job               JobPart    `json:"job"`
	VM                VMPart     `json:"vm"`
	Files             []Resource `json:"files,omitempty"`
	SubjectSource     string     `json:"subjectSource"`
	SubjectsDropped   int        `json:"subjectsDropped,omitempty"`
	NetworkDropped    int        `json:"networkDropped,omitempty"`
	ControllerVersion string     `json:"controllerVersion,omitempty"`
}

// JobPart is the GitHub job.
type JobPart struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"runId"`
	RunAttempt int    `json:"runAttempt,omitempty"`
	Name       string `json:"name,omitempty"`
	Workflow   string `json:"workflow,omitempty"`
	Repository string `json:"repository"`
	HeadSHA    string `json:"headSha,omitempty"`
	HeadBranch string `json:"headBranch,omitempty"`
}

// VMPart is the VM of the job.
type VMPart struct {
	Name        string `json:"name"`
	Zone        string `json:"zone,omitempty"`
	MachineType string `json:"machineType,omitempty"`
	Image       string `json:"image,omitempty"`
	Isolation   string `json:"isolation"`
}

// Job is the input of Build from the controller (trusted values).
type Job struct {
	Owner, Repo         string
	JobID, RunID        int64
	RunAttempt          int
	JobName, Workflow   string
	HeadSHA, HeadBranch string
	VM, Zone, Machine   string
	Image, Isolation    string
	Started, Finished   time.Time
	ControllerVersion   string
	Parts               []string
}

// URL is the GitHub URL of the job: the event of the statement.
func (j Job) URL() string {
	return fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d", j.Owner, j.Repo, j.RunID, j.JobID)
}

// Input is the per-job file content (nil: no file) and the folder of the
// job (gs://BUCKET/jobs/DATE/VM).
type Input struct {
	Folder string
	Files  map[string][]byte
}

// ErrNoFiles is the error of Build when the job has neither the exec
// trace nor the report: there is nothing to attest.
var ErrNoFiles = errors.New("no exec trace and no report")

var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Build makes the statement of a job.
func Build(j Job, in Input) (Statement, error) {
	if !ownerRe.MatchString(j.Owner) || !repoRe.MatchString(j.Repo) || j.JobID <= 0 || j.RunID <= 0 || j.VM == "" {
		return Statement{}, fmt.Errorf("attest: the job identity is not complete")
	}
	exec, prof := in.Files[FileExec], in.Files[FileProfile]
	if exec == nil && prof == nil {
		return Statement{}, ErrNoFiles
	}
	iso := strings.ToLower(j.Isolation)
	if iso != "strict" {
		iso = "standard"
	}
	folder := strings.TrimRight(in.Folder, "/")
	desc := func(name string, b []byte) Resource {
		r := Resource{Name: name, Digest: Digest{"sha256": sum(b)}}
		if folder != "" {
			r.URI = folder + "/" + name
		}
		if strings.HasSuffix(name, ".gz") {
			r.MediaType = "application/gzip"
		}
		return r
	}
	st := Statement{Type: StatementType, PredicateType: PredicateType}
	p := &st.Predicate
	p.Monitor = Monitor{Type: MonitorType}
	if len(j.Parts) > 0 {
		parts := append([]string(nil), j.Parts...)
		sort.Strings(parts)
		p.Monitor.TracePolicy = map[string]any{"parts": parts}
	}
	p.MonitoredProcess = MonitoredProcess{HostID: HostGitHub, Type: BuildTypeGHA, Event: j.URL()}
	if exec != nil {
		r := desc(FileExec, exec)
		if n, err := countLines(exec); err == nil {
			r.Annotations = map[string]any{"processes": n}
		}
		p.MonitorLog.Process = []Resource{r}
	}
	if b := in.Files[FileNet]; b != nil {
		net, dropped, err := ParseFlows(b)
		if err == nil {
			p.MonitorLog.Network, p.JobVM.NetworkDropped = net, dropped
		}
	}
	if !j.Started.IsZero() || !j.Finished.IsZero() {
		p.Metadata = &Metadata{BuildStartedOn: rfc(j.Started), BuildFinishedOn: rfc(j.Finished)}
	}
	sha := strings.ToLower(j.HeadSHA)
	if !shaRe.MatchString(sha) {
		sha = ""
	}
	p.JobVM.Job = JobPart{ID: j.JobID, RunID: j.RunID, RunAttempt: j.RunAttempt, Name: cut(j.JobName, 256),
		Workflow: cut(j.Workflow, 256), Repository: j.Owner + "/" + j.Repo, HeadSHA: sha, HeadBranch: cut(j.HeadBranch, 256)}
	p.JobVM.VM = VMPart{Name: j.VM, Zone: j.Zone, MachineType: j.Machine, Image: cut(j.Image, 512), Isolation: iso}
	p.JobVM.ControllerVersion = cut(j.ControllerVersion, 64)
	for _, name := range []string{FileNet, FileInventory, FileProfile, FileSubjects} {
		if b := in.Files[name]; b != nil {
			p.JobVM.Files = append(p.JobVM.Files, desc(name, b))
		}
	}
	subs, dropped := ParseSubjects(in.Files[FileSubjects])
	if len(subs) > 0 {
		st.Subject, p.JobVM.SubjectSource, p.JobVM.SubjectsDropped = subs, "subjects.txt", dropped
	} else {
		d := sum(exec)
		if exec == nil {
			d = sum(prof)
		}
		st.Subject, p.JobVM.SubjectSource = []Resource{{Name: j.URL(), Digest: Digest{"sha256": d}}}, "job"
		p.JobVM.SubjectsDropped = dropped
	}
	return st, nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// gunzip returns a reader of the gzip content, at most MaxRawBytes.
func gunzip(b []byte) (io.Reader, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.LimitReader(zr, MaxRawBytes), nil
}

// countLines counts the JSON lines of a gzip file. It reads the content
// as a stream with a fixed buffer (TM-4).
func countLines(b []byte) (int, error) {
	r, err := gunzip(b)
	if err != nil {
		return 0, err
	}
	buf := make([]byte, 32<<10)
	n, last := 0, byte('\n')
	for {
		k, err := r.Read(buf)
		if k > 0 {
			n += bytes.Count(buf[:k], []byte{'\n'})
			last = buf[k-1]
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return n + boolInt(last != '\n'), nil
}

// eachLine calls fn for each line of r (without the newline) that has at
// most MaxLineBytes. It skips a longer line, so it never holds more than
// one buffer. It stops at the end or at a read error.
func eachLine(r io.Reader, fn func([]byte)) {
	br := bufio.NewReaderSize(r, MaxLineBytes)
	skip := false
	for {
		line, err := br.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			skip = true
			continue
		case skip:
			skip = false
		case len(line) > 0:
			fn(bytes.TrimSuffix(line, []byte{'\n'}))
		}
		if err != nil {
			return
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hostRe is a DNS name of the flow file.
var hostRe = regexp.MustCompile(`^[A-Za-z0-9_](?:[A-Za-z0-9_.-]{0,252})$`)

// ParseFlows returns the distinct destinations of a flow file
// (net.jsonl.gz; docs/ebpf.md "Flow file"), sorted, at most MaxNetwork,
// and the count of the destinations after the limit. A line that is not
// valid is skipped. After MaxFlowKeys distinct destinations, each line of
// a new destination adds one to the count and is not kept.
func ParseFlows(b []byte) ([]Network, int, error) {
	r, err := gunzip(b)
	if err != nil {
		return nil, 0, err
	}
	type key struct {
		host, ip string
		port     int
	}
	m := map[key]*Network{}
	over := 0
	// A line at a time with a bounded buffer (TM-4): a bad or too long
	// line is skipped, a cut stream keeps what we have.
	eachLine(r, func(b []byte) {
		var l struct {
			Host   string `json:"host"`
			Addr   string `json:"addr"`
			Port   int    `json:"port"`
			Result string `json:"result"`
			Cut    bool   `json:"cut"`
		}
		if json.Unmarshal(b, &l) != nil {
			return
		}
		if l.Cut || l.Port <= 0 || l.Port > 65535 {
			return
		}
		host := strings.ToLower(strings.TrimSuffix(l.Host, "."))
		if host != "" && !hostRe.MatchString(host) {
			host = ""
		}
		ip := ""
		if a, err := netip.ParseAddr(l.Addr); err == nil {
			ip = a.Unmap().String()
		}
		if host == "" && ip == "" {
			return
		}
		k := key{host, ip, l.Port}
		n := m[k]
		if n == nil {
			if len(m) >= MaxFlowKeys {
				over++
				return
			}
			n = &Network{Hostname: host, IP: ip, Port: l.Port, Protocol: "tcp"}
			m[k] = n
		}
		n.Connections++
		if l.Result == "failed" {
			n.Failed++
		}
	})
	out := make([]Network, 0, len(m))
	for _, n := range m {
		out = append(out, *n)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Hostname != b.Hostname {
			return a.Hostname < b.Hostname
		}
		if a.IP != b.IP {
			return a.IP < b.IP
		}
		return a.Port < b.Port
	})
	dropped := over
	if len(out) > MaxNetwork {
		dropped += len(out) - MaxNetwork
		out = out[:MaxNetwork]
	}
	return out, dropped, nil
}

// subjectRe is one line of sha256sum: the digest, a space, a space or a
// star (binary mode), and the name.
var subjectRe = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)

// ParseSubjects reads subjects.txt (the format of sha256sum). It keeps at
// most MaxSubjects valid lines with distinct digests and names, and
// returns the count of the other lines that it dropped (bad lines and
// lines after the limit). A file over MaxSubjectsBytes gives no subject.
func ParseSubjects(b []byte) ([]Resource, int) {
	if len(b) == 0 {
		return nil, 0
	}
	if len(b) > MaxSubjectsBytes {
		trimmed := bytes.TrimRight(b, "\n")
		if len(trimmed) == 0 {
			return nil, 1
		}
		return nil, bytes.Count(trimmed, []byte{'\n'}) + 1
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	var out []Resource
	seen := map[string]bool{}
	dropped := 0
	for _, l := range lines {
		l = strings.TrimSuffix(l, "\r")
		m := subjectRe.FindStringSubmatch(l)
		if m == nil || len(m[2]) > maxName || !printable(m[2]) || len(out) >= MaxSubjects {
			dropped++
			continue
		}
		k := m[1] + " " + m[2]
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, Resource{Name: m[2], Digest: Digest{"sha256": m[1]}})
	}
	return out, dropped
}

// printable tells if a name has no control character and is valid UTF-8.
func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return false
		}
	}
	return true
}
