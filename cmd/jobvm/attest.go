// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/attest"
)

// attestCmd checks the runtime attestation of a job
// (docs/design/runtime-attestation-2026-11.md, "The verify command").
// It needs no cloud access: the public key and the envelope are files.
func attestCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] != "verify" {
		fmt.Fprintln(out, "usage: jobvm attest verify --key PUB.pem [--artifact FILE | --digest sha256:HEX] [--repo OWNER/REPO] [--isolation strict] [--job-url URL] [--files DIR] [--json] ENVELOPE.intoto.jsonl")
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
			return 0, nil
		}
		return 2, errors.New("attest: want the subcommand verify")
	}
	return attestVerify(ctx, args[1:], out)
}

var digestArgRe = regexp.MustCompile(`^(sha256:)?([0-9a-f]{64})$`)

func attestVerify(_ context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("attest verify", flag.ContinueOnError)
	fs.SetOutput(out)
	keyFile := fs.String("key", "", "the public key (PEM) of the install: gcloud kms keys versions get-public-key")
	artifact := fs.String("artifact", "", "a file that must be a subject of the attestation")
	digest := fs.String("digest", "", "a digest sha256:HEX that must be a subject of the attestation")
	repo := fs.String("repo", "", "the repository OWNER/REPO that the job must have")
	isolation := fs.String("isolation", "", "the isolation level that the job must have (strict or standard)")
	jobURL := fs.String("job-url", "", "the GitHub job URL that the attestation must have")
	files := fs.String("files", "", "a copy of the job folder: check the digest of each file of the statement that is in it")
	asJSON := fs.Bool("json", false, "print the statement as JSON")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if fs.NArg() != 1 || *keyFile == "" {
		return 2, errors.New("attest verify: want --key PUB.pem and one envelope file")
	}
	if *artifact != "" && *digest != "" {
		return 2, errors.New("attest verify: use --artifact or --digest, not both")
	}
	pemBytes, err := os.ReadFile(*keyFile)
	if err != nil {
		return 2, err
	}
	pub, err := attest.ParsePublicKey(pemBytes)
	if err != nil {
		return 2, fmt.Errorf("--key: %w", err)
	}
	env, err := readEnvelope(fs.Arg(0))
	if err != nil {
		return 2, err
	}
	st, err := attest.Verify(env, pub)
	if err != nil {
		fmt.Fprintln(out, "FAIL signature:", err)
		return 1, nil
	}
	p := st.Predicate
	var fails []string
	fmt.Fprintln(out, "ok   signature")
	want := ""
	if *artifact != "" {
		b, err := os.ReadFile(*artifact)
		if err != nil {
			return 2, err
		}
		s := sha256.Sum256(b)
		want = hex.EncodeToString(s[:])
	} else if *digest != "" {
		m := digestArgRe.FindStringSubmatch(strings.ToLower(*digest))
		if m == nil {
			return 2, fmt.Errorf("--digest: want sha256:HEX, got %q", *digest)
		}
		want = m[2]
	}
	if want != "" {
		name := ""
		for _, s := range st.Subject {
			if s.Digest["sha256"] == want {
				name = s.Name
				break
			}
		}
		if name == "" {
			fails = append(fails, "subject: no subject has sha256:"+want)
		} else {
			fmt.Fprintf(out, "ok   subject %s sha256:%s\n", name, want)
		}
	}
	check := func(what, got, want string) {
		if want == "" {
			return
		}
		if !strings.EqualFold(got, want) {
			fails = append(fails, fmt.Sprintf("%s: %q, want %q", what, got, want))
			return
		}
		fmt.Fprintf(out, "ok   %s %s\n", what, got)
	}
	check("repository", p.JobVM.Job.Repository, *repo)
	check("isolation", p.JobVM.VM.Isolation, *isolation)
	check("job", p.MonitoredProcess.Event, *jobURL)
	if *files != "" {
		var descs []attest.Resource
		descs = append(descs, p.MonitorLog.Process...)
		descs = append(descs, p.JobVM.Files...)
		for _, d := range descs {
			if d.Name == "" || strings.ContainsAny(d.Name, `/\`) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(*files, d.Name))
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(out, "skip file %s: not in %s\n", d.Name, *files)
				continue
			}
			if err != nil {
				return 2, err
			}
			s := sha256.Sum256(b)
			if hex.EncodeToString(s[:]) != d.Digest["sha256"] {
				fails = append(fails, "file "+d.Name+": the digest does not match")
				continue
			}
			fmt.Fprintf(out, "ok   file %s\n", d.Name)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
	} else {
		printStatement(out, st)
	}
	if len(fails) > 0 {
		for _, f := range fails {
			fmt.Fprintln(out, "FAIL", f)
		}
		return 1, nil
	}
	return 0, nil
}

// readEnvelope reads the first non-empty line of an .intoto.jsonl file
// (or a JSON file with one envelope).
func readEnvelope(path string) (attest.Envelope, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return attest.Envelope{}, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var env attest.Envelope
	for sc.Scan() {
		l := bytes.TrimSpace(sc.Bytes())
		if len(l) == 0 {
			continue
		}
		if err := json.Unmarshal(l, &env); err != nil {
			break
		}
		return env, nil
	}
	// A pretty-printed JSON file.
	if err := json.Unmarshal(b, &env); err != nil {
		return attest.Envelope{}, fmt.Errorf("%s: not a DSSE envelope: %w", path, err)
	}
	return env, nil
}

func printStatement(out io.Writer, st attest.Statement) {
	p := st.Predicate
	fmt.Fprintf(out, "\njob        %s\n", p.MonitoredProcess.Event)
	fmt.Fprintf(out, "repository %s  commit %s  ref %s\n", p.JobVM.Job.Repository, p.JobVM.Job.HeadSHA, p.JobVM.Job.HeadBranch)
	fmt.Fprintf(out, "vm         %s  zone %s  machine %s  isolation %s\n", p.JobVM.VM.Name, p.JobVM.VM.Zone, p.JobVM.VM.MachineType, p.JobVM.VM.Isolation)
	if p.JobVM.VM.Image != "" {
		fmt.Fprintf(out, "image      %s\n", p.JobVM.VM.Image)
	}
	if p.Metadata != nil {
		fmt.Fprintf(out, "time       %s to %s\n", p.Metadata.BuildStartedOn, p.Metadata.BuildFinishedOn)
	}
	fmt.Fprintf(out, "subjects   %d (%s)\n", len(st.Subject), p.JobVM.SubjectSource)
	for _, pr := range p.MonitorLog.Process {
		fmt.Fprintf(out, "exec tree  sha256:%s  processes %v\n", pr.Digest["sha256"], pr.Annotations["processes"])
	}
	fmt.Fprintf(out, "network    %d destinations", len(p.MonitorLog.Network))
	if p.JobVM.NetworkDropped > 0 {
		fmt.Fprintf(out, " (+%d not listed)", p.JobVM.NetworkDropped)
	}
	fmt.Fprintln(out)
	for _, n := range p.MonitorLog.Network {
		host := n.Hostname
		if host == "" {
			host = "(no name)"
		}
		fmt.Fprintf(out, "  %-40s %-39s %5d  %d conn", host, n.IP, n.Port, n.Connections)
		if n.Failed > 0 {
			fmt.Fprintf(out, ", %d failed", n.Failed)
		}
		fmt.Fprintln(out)
	}
}
