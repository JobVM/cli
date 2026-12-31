// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package doctor has the home-lab checks for the jobvm CLI. All calls are
// read-only: the Incus API (GET only), the controller /status, and local
// files. The checks never print a value from the env file.
package doctor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

func init() {
	provider.RegisterDoctor("homelab", func() provider.Doctor { return &Doctor{} })
}

// DefaultEnvFile is where the systemd unit reads its settings.
const DefaultEnvFile = "/etc/jobvm/jobvm.env"

// Doctor is the home-lab implementation of provider.Doctor.
type Doctor struct {
	HTTP *http.Client // for the controller /status; nil: 10 s client
	// Incus answers Incus API GETs; nil: the unix socket from the env file.
	Incus func(ctx context.Context, path string, out any) error
	Stat  func(string) (os.FileInfo, error) // nil: os.Stat
}

// ReadEnvFile reads KEY=VALUE lines. It ignores comments and blank lines.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return out, sc.Err()
}

type checker struct {
	d       *Doctor
	file    string
	env     map[string]string
	fileErr error
}

func (d *Doctor) newChecker(o provider.DoctorOptions) *checker {
	file := o.Params["env-file"]
	if file == "" {
		file = DefaultEnvFile
	}
	env, err := ReadEnvFile(file)
	if env == nil {
		env = map[string]string{}
	}
	return &checker{d: d, file: file, env: env, fileErr: err}
}

func (c *checker) get(k, def string) string {
	if v := c.env[k]; v != "" {
		return v
	}
	return def
}

func (c *checker) stat(p string) (os.FileInfo, error) {
	if c.d.Stat != nil {
		return c.d.Stat(p)
	}
	return os.Stat(p)
}

// Preflight implements the preflight stage (core.Preflighter).
func (d *Doctor) Preflight(ctx context.Context, o provider.DoctorOptions) ([]provider.Check, error) {
	c := d.newChecker(o)
	return []provider.Check{
		{ID: "pre.hl.env", Title: "The env file is complete and private", Run: c.envFile},
		{ID: "pre.hl.kvm", Title: "KVM is available for virtual machines", Run: c.kvm},
		{ID: "pre.hl.incus", Title: "The Incus daemon answers", Run: c.incus},
		{ID: "pre.hl.image", Title: "The runner image exists in Incus", Run: c.image},
	}, nil
}

// Discover implements provider.Doctor (stage deployed and later).
func (d *Doctor) Discover(ctx context.Context, o provider.DoctorOptions) (*provider.Install, []provider.Check, error) {
	c := d.newChecker(o)
	inst := &provider.Install{
		Provider:      "homelab",
		Name:          o.Name,
		RunnerScope:   c.get("JOBVM_RUNNER_SCOPE", "repo"),
		GitHubHost:    c.get("JOBVM_GITHUB_HOST", ""),
		RunnerVersion: c.get("JOBVM_RUNNER_VERSION", ""),
		Env:           c.get("JOBVM_ENV", ""),
		GitHubCredential: func(ctx context.Context) (provider.Credential, error) {
			return c.credential()
		},
	}
	for _, p := range strings.Split(c.env["JOBVM_ALLOWED_OWNERS"], ",") {
		if p = strings.TrimSpace(p); p != "" {
			inst.Owners = append(inst.Owners, p)
		}
	}
	if u := o.Params["controller-url"]; u != "" {
		inst.ControllerURL = u
		inst.ServiceURLs = []string{u}
	}
	return inst, []provider.Check{
		{ID: "hl.controller", Title: "The controller answers /status", Run: c.controller},
		{ID: "hl.instances", Title: "Runner instances in Incus", Run: c.instances},
		{ID: "hl.job-usage", Title: "Job usage this month and the soft job limit", Run: c.jobUsage},
		{ID: "hl.license", Title: "License lease (never fails: a job is never refused)", Run: c.licenseCheck},
		{ID: "hl.vendor-telemetry", Title: "Vendor telemetry: on or off (information; never fails)", Run: c.vendorTelemetryCheck},
	}, nil
}

func pass(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(format, a...)}
}

func fail(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func warn(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func skip(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Skip, Reason: fmt.Sprintf(format, a...)}
}

func (c *checker) envFile(context.Context) provider.Result {
	if c.fileErr != nil {
		return fail("jobvm init --provider homelab, or copy deploy/homelab/jobvm.env.example to "+c.file,
			"cannot read %s: %v", c.file, c.fileErr)
	}
	r := pass("%s has the required settings", c.file)
	if fi, err := c.stat(c.file); err == nil && fi.Mode().Perm()&0o077 != 0 {
		r = warn("chmod 600 "+c.file, "%s is readable by other users (mode %o)", c.file, fi.Mode().Perm())
	}
	var missing []string
	if c.env["JOBVM_PROVIDER"] != "homelab" {
		missing = append(missing, "JOBVM_PROVIDER=homelab")
	}
	if c.env["JOBVM_ALLOWED_OWNERS"] == "" {
		missing = append(missing, "JOBVM_ALLOWED_OWNERS")
	}
	cred, err := c.credential()
	if err != nil {
		missing = append(missing, err.Error())
	} else if cred.Kind == "none" {
		missing = append(missing, "GITHUB_APP_ID with GITHUB_APP_PRIVATE_KEY_FILE, or GITHUB_TOKEN_FILE")
	}
	if len(missing) > 0 {
		r = fail("set the values in "+c.file+docsurl.Links(" (docs/homelab.md, Configuration)"), "%d settings are missing", len(missing))
		r.Details = missing
		return r
	}
	r.Details = append(r.Details, "GitHub credential: "+cred.Kind+" ("+cred.Source+")")
	return r
}

// credential loads the GitHub credential in memory. It never prints it.
func (c *checker) credential() (provider.Credential, error) {
	read := func(k string) (string, string, error) {
		if v := c.env[k]; v != "" {
			return v, "env " + k, nil
		}
		if p := c.env[k+"_FILE"]; p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return "", "", fmt.Errorf("%s_FILE: %v", k, err)
			}
			return strings.TrimSpace(string(b)), "file " + p, nil
		}
		return "", "", nil
	}
	if id := c.env["GITHUB_APP_ID"]; id != "" {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return provider.Credential{}, fmt.Errorf("GITHUB_APP_ID is not a number")
		}
		key, src, err := read("GITHUB_APP_PRIVATE_KEY")
		if err != nil {
			return provider.Credential{}, err
		}
		if key == "" {
			return provider.Credential{}, fmt.Errorf("GITHUB_APP_PRIVATE_KEY_FILE is not set")
		}
		return provider.Credential{Kind: "app", Source: src, AppID: n, PrivateKey: []byte(key)}, nil
	}
	tok, src, err := read("GITHUB_TOKEN")
	if err != nil {
		return provider.Credential{}, err
	}
	if tok != "" {
		return provider.Credential{Kind: "token", Source: src, Token: tok}, nil
	}
	return provider.Credential{Kind: "none", Source: c.file}, nil
}

func (c *checker) kvm(context.Context) provider.Result {
	if c.get("JOBVM_INCUS_TYPE", "virtual-machine") == "container" {
		return pass("instance type container: KVM not needed")
	}
	fi, err := c.stat("/dev/kvm")
	if err != nil {
		return fail("turn on hardware virtualization in the BIOS and load kvm_intel or kvm_amd; or set JOBVM_INCUS_TYPE=container",
			"/dev/kvm: %v", err)
	}
	if fi.Mode()&os.ModeDevice == 0 {
		return fail("run ls -l /dev/kvm; load kvm_intel or kvm_amd with modprobe", "/dev/kvm is not a device")
	}
	return pass("/dev/kvm exists")
}

func (c *checker) incusGet(ctx context.Context, path string, out any) error {
	if c.d.Incus != nil {
		return c.d.Incus(ctx, path, out)
	}
	if c.env["JOBVM_INCUS_URL"] != "" {
		return errRemote
	}
	sock := c.get("JOBVM_INCUS_SOCKET", "/var/lib/incus/unix.socket")
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Timeout: 10 * time.Second, Transport: tr}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://incus"+path, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		Metadata json.RawMessage `json:"metadata"`
		Error    string          `json:"error"`
		Code     int             `json:"error_code"`
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("incus %s: HTTP %d: read body: %w", path, resp.StatusCode, err)
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("incus %s: HTTP %d", path, resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 {
		return &incusError{Code: resp.StatusCode, Msg: env.Error}
	}
	return json.Unmarshal(env.Metadata, out)
}

type incusError struct {
	Code int
	Msg  string
}

func (e *incusError) Error() string { return fmt.Sprintf("incus: HTTP %d: %s", e.Code, e.Msg) }

var errRemote = fmt.Errorf("remote Incus daemon (JOBVM_INCUS_URL): not checked by this version")

func (c *checker) project() string { return c.get("JOBVM_INCUS_PROJECT", "default") }

func (c *checker) incus(ctx context.Context) provider.Result {
	var srv struct {
		APIStatus   string `json:"api_status"`
		Environment struct {
			ServerVersion string `json:"server_version"`
		} `json:"environment"`
	}
	if err := c.incusGet(ctx, "/1.0", &srv); err != nil {
		if err == errRemote {
			return skip("%v", err)
		}
		return fail("install Incus and run incus admin init; the user needs the group incus-admin", "%v", err)
	}
	var proj map[string]any
	if err := c.incusGet(ctx, "/1.0/projects/"+url.PathEscape(c.project()), &proj); err != nil {
		return fail("incus project create "+c.project()+" -c features.images=false -c features.profiles=false",
			"Incus %s answers, but project %s: %v", srv.Environment.ServerVersion, c.project(), err)
	}
	return pass("Incus %s, project %s", srv.Environment.ServerVersion, c.project())
}

func (c *checker) image(ctx context.Context) provider.Result {
	alias := c.get("JOBVM_IMAGE_X64", "jobvm-runner")
	if strings.Contains(alias, ":") {
		return skip("image %s comes from a remote; not checked", alias)
	}
	var a struct {
		Target string `json:"target"`
	}
	err := c.incusGet(ctx, "/1.0/images/aliases/"+url.PathEscape(alias)+"?project="+url.QueryEscape(c.project()), &a)
	if err == errRemote {
		return skip("%v", err)
	}
	var ie *incusError
	if err != nil && !errors.As(err, &ie) {
		return skip("Incus does not answer; see pre.hl.incus")
	}
	if err != nil {
		return fail("set JOBVM_IMAGE_X64=images:ubuntu/24.04/cloud in "+c.file+docsurl.Links(" (the stock image; docs/homelab.md, Image)")+", or import an image with the alias "+alias+" into project "+c.project(), "image alias %s: %v", alias, err)
	}
	return pass("image alias %s -> %.12s", alias, a.Target)
}

func (c *checker) controller(ctx context.Context) provider.Result {
	listen := c.get("JOBVM_LISTEN", "127.0.0.1:8080")
	if strings.HasPrefix(listen, "0.0.0.0:") || strings.HasPrefix(listen, ":") {
		listen = "127.0.0.1:" + listen[strings.LastIndex(listen, ":")+1:]
	}
	hc := c.d.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listen+"/status", nil)
	if err != nil {
		return fail("set JOBVM_LISTEN to a valid host:port in "+c.file, "invalid JOBVM_LISTEN %q: %v", listen, err)
	}
	t := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return fail("docker compose up -d, or systemctl start jobvm-controller; then journalctl -u jobvm-controller", "GET http://%s/status: %v", listen, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail("run journalctl -u jobvm-controller, or docker compose logs", "GET /status: HTTP %d", resp.StatusCode)
	}
	return pass("HTTP 200 in %dms on %s", time.Since(t).Milliseconds(), listen)
}

func (c *checker) instances(ctx context.Context) provider.Result {
	var list []struct {
		Name      string    `json:"name"`
		Status    string    `json:"status"`
		CreatedAt time.Time `json:"created_at"`
	}
	err := c.incusGet(ctx, "/1.0/instances?recursion=1&project="+url.QueryEscape(c.project()), &list)
	if err == errRemote {
		return skip("%v", err)
	}
	if err != nil {
		return fail("run systemctl status incus; run incus list", "list instances: %v", err)
	}
	n, stopped := 0, 0
	for _, i := range list {
		if !strings.HasPrefix(i.Name, "jobvm-") {
			continue
		}
		n++
		if i.Status == "Stopped" && time.Since(i.CreatedAt) > 20*time.Minute {
			stopped++
		}
	}
	if stopped > 0 {
		return warn("the janitor deletes them; run journalctl -u jobvm-controller when the number grows",
			"%d runner instances, %d stopped for more than 20m", n, stopped)
	}
	return pass("%d runner instances, none orphaned", n)
}
