// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The commands that show the data of the console: clients of the JSON API
// GET /console/api/v1/NAME (internal/consoleapi). A command is one
// featureCmd with the text output. The flags come from the parameters of the
// Spec, so the CLI, the API and the MCP tool have the same filters.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/textcut"
)

const consoleAPIName = "console API"

// feature calls one feature with checked parameters. face is "cli" or "mcp".
func (c *consoleAPI) feature(ctx context.Context, s consoleapi.Spec, q consoleapi.Query, face string) (*consoleapi.Envelope, error) {
	u, body := c.Base+consoleapi.Path+s.Name, io.Reader(nil)
	if s.Method() == http.MethodGet {
		if v := q.Values().Encode(); v != "" {
			u += "?" + v
		}
	} else {
		b, err := json.Marshal(q.JSON(s))
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, s.Method(), u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(consoleapi.FaceHeader, face)
	if len(c.Exclude) > 0 {
		req.Header.Set(consoleapi.ExcludeHeader, strings.Join(c.Exclude, ","))
	}
	b, err := c.do(req, consoleAPIName)
	if err != nil {
		return nil, err
	}
	var env consoleapi.Envelope
	if err := json.Unmarshal(b, &env); err != nil || len(env.Data) == 0 {
		return nil, fmt.Errorf("%s: bad answer", consoleAPIName)
	}
	return &env, nil
}

// specFlags adds a flag for each parameter of s that fixed does not have. An
// "_" of the name is a "-" in the flag. The result has the given values.
func specFlags(fs *flag.FlagSet, s consoleapi.Spec, fixed map[string]string) map[string][]string {
	in := map[string][]string{}
	for k, v := range fixed {
		in[k] = []string{v}
	}
	for _, p := range s.Params {
		if _, ok := fixed[p.Name]; ok {
			continue
		}
		text := p.Description
		if len(p.Enum) > 0 {
			text += ": " + strings.Join(p.Enum, ", ")
		}
		if p.Default != "" {
			text += " (default " + p.Default + ")"
		}
		set := func(v string) error { in[p.Name] = []string{v}; return nil }
		name := strings.ReplaceAll(p.Name, "_", "-")
		if p.Type == consoleapi.Boolean {
			fs.BoolFunc(name, text, set)
		} else {
			fs.Func(name, text, set)
		}
	}
	// One word for the period in each command: --since 7d.
	if fs.Lookup("days") != nil && fs.Lookup("since") == nil {
		fs.Func("since", "the same as --days, for example --since 7d", func(v string) error {
			n, ok := strings.CutSuffix(v, "d")
			if !ok {
				return fmt.Errorf("want days, for example 7d")
			}
			in["days"] = []string{n}
			return nil
		})
	}
	return in
}

// flagForWord names the flag for a value without its flag: "jobs failed" is
// "jobs --view failed". "": no flag has such a value.
func flagForWord(s consoleapi.Spec, word string) string {
	for _, p := range s.Params {
		if slices.Contains(p.Enum, word) {
			return fmt.Sprintf(". Did you mean --%s %s?", strings.ReplaceAll(p.Name, "_", "-"), word)
		}
	}
	return ""
}

// featureCmd runs one command. name is the command for the help. fixed has
// the parameters that are not flags, for example the ID. With --json, it
// prints the data of the API. The exit code is 1 when a read of the
// controller failed: the output is then not complete.
func featureCmd[T consoleapi.Result](ctx context.Context, name, usage string, s consoleapi.Spec, fixed map[string]string, args []string, out io.Writer, print func(io.Writer, common, T)) (int, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	in := specFlags(fs, s, fixed)
	asJSON := fs.Bool("json", false, "print JSON (the data of the console API)")
	consoleURL := fs.String("console-url", "", "the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	if err := parseFlags(fs, args, out, usage); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("%s: unexpected argument %q%s", name, fs.Arg(0), flagForWord(s, fs.Arg(0)))
	}
	q, err := s.Parse(in)
	if err != nil {
		return 2, fmt.Errorf("%s: %w", name, err)
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	a, err := optimizeTarget(ctx, c, *consoleURL)
	if err != nil {
		return targetCode(err), err
	}
	env, err := a.feature(ctx, s, q, "cli")
	if err != nil {
		return 1, err
	}
	var v T
	if err := json.Unmarshal(env.Data, &v); err != nil {
		return 1, fmt.Errorf("%s: bad answer data: %w", consoleAPIName, err)
	}
	r := v.Quality()
	code := 0
	if len(r.Errors) > 0 {
		code = 1
	}
	if *asJSON {
		var b bytes.Buffer
		if err := json.Indent(&b, env.Data, "", "  "); err != nil {
			return 1, err
		}
		fmt.Fprintln(out, b.String())
		if p, ok := any(v).(interface{ NextPart() string }); ok && p.NextPart() != "" {
			fmt.Fprintln(stderr, "Note: the JSON data has only a part of the list: "+p.NextPart())
		}
		return code, nil
	}
	for _, e := range r.Errors {
		fmt.Fprintf(out, "Error: %s. Some values are missing in this output.\n", textcut.Printable(e))
	}
	for _, f := range r.Failures {
		if f.Permission != "" {
			fmt.Fprintf(out, "Missing permission: %s", f.Permission)
			if f.Role != "" {
				fmt.Fprintf(out, ", for example with the role %s", f.Role)
			}
			fmt.Fprintln(out, ".")
		}
		if f.Next != "" {
			fmt.Fprintln(out, textcut.Printable(f.Next))
		}
	}
	if r.Part != "" {
		fmt.Fprintf(out, "Note: these numbers do not cover the full period: %s.\n", textcut.Printable(strings.TrimSuffix(r.Part, ".")))
	}
	if r.Note != "" {
		fmt.Fprintf(out, "Note: %s\n", textcut.Printable(r.Note))
	}
	if r.Refreshing {
		fmt.Fprintf(out, "Note: the data is from %s UTC. JobVM is updating it: run the command again in one minute.\n", r.ReadAt.UTC().Format("2006-01-02 15:04"))
	}
	print(out, c, v)
	return code, nil
}
