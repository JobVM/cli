// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/setup"
	"github.com/jobvm/cli/provider"
)

// SecretRef is an env variable that Cloud Run fills from Secret Manager.
type SecretRef struct {
	Secret  string // secret ID or projects/P/secrets/S
	Version string // "latest" or a number
}

// Service is the part of the Cloud Run v2 service that the checks read.
type Service struct {
	Name     string            `json:"name"`
	URI      string            `json:"uri"`
	URLs     []string          `json:"urls"`
	Labels   map[string]string `json:"labels"`
	Updated  time.Time         `json:"updateTime"` // of the last change, thus of the newest revision
	Template struct {
		ServiceAccount string `json:"serviceAccount"`
		// Scaling: the minimum instances of the revision
		// (controller_min_instances).
		Scaling struct {
			MinInstanceCount int `json:"minInstanceCount"`
		} `json:"scaling"`
		Containers []struct {
			Image string `json:"image"`
			// StartupProbe: nil is the default TCP probe of Cloud Run
			// (controller_startup_probe = false or an older module).
			StartupProbe *struct {
				HTTPGet *struct {
					Path string `json:"path"`
				} `json:"httpGet"`
			} `json:"startupProbe"`
			Env []struct {
				Name        string `json:"name"`
				Value       string `json:"value"`
				ValueSource *struct {
					SecretKeyRef struct {
						Secret  string `json:"secret"`
						Version string `json:"version"`
					} `json:"secretKeyRef"`
				} `json:"valueSource"`
			} `json:"env"`
		} `json:"containers"`
	} `json:"template"`
	TerminalCondition struct {
		State   string `json:"state"`
		Message string `json:"message"`
	} `json:"terminalCondition"`
	LatestReadyRevision string `json:"latestReadyRevision"`
}

// Facts is what discovery found. The checks read it. Missing parts fall
// back to the names that the Terraform module uses.
type Facts struct {
	Name, Project, Region string
	Service               *Service // nil when the Cloud Run service is missing
	ServiceErr            error
	Env                   map[string]string    // plain env values
	Secrets               map[string]SecretRef // env name -> secret
	TFOutputs             map[string]string    // non-sensitive Terraform outputs
	TFLocked              bool                 // .terraform.tfstate.lock.info exists
	TFErr                 error
	TFDir                 string // the --tf folder
	TFRemote              string // the type of a remote backend: no local state
	Params                map[string]string
	origin                *originCache // Origin(); nil: no value
}

// Get returns an env value or the default.
func (f *Facts) Get(k, def string) string {
	if v := strings.TrimSpace(f.Env[k]); v != "" {
		return v
	}
	return def
}

// noSecrets tells that the user gave --no-secret-access.
func (f *Facts) noSecrets() bool { return f.Params["no-secret-access"] == "true" }

// Labels returns the label settings of the controller. Nil: the service is
// not known.
func (f *Facts) Labels() *provider.LabelSettings {
	if f.Service == nil {
		return nil
	}
	return &provider.LabelSettings{RunsOn: f.Get("JOBVM_RUNSON_LABELS", "false"), Plain: f.Get("JOBVM_PLAIN_LABELS", "")}
}

// List returns a comma-separated env value as a list.
func (f *Facts) List(k string) []string {
	var out []string
	for _, p := range strings.Split(f.Env[k], ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Param returns a CLI parameter as an int.
func (f *Facts) IntParam(k string, def int) int {
	if v, err := strconv.Atoi(f.Params[k]); err == nil && v > 0 {
		return v
	}
	return def
}

// ServiceName is the Cloud Run service name.
func (f *Facts) ServiceName() string { return f.Name + "-controller" }

// ControllerSA is the controller service account e-mail.
func (f *Facts) ControllerSA() string {
	if f.Service != nil && f.Service.Template.ServiceAccount != "" {
		return f.Service.Template.ServiceAccount
	}
	return f.Get("JOBVM_TASKS_SA", fmt.Sprintf("%s-controller@%s.iam.gserviceaccount.com", f.Name, f.Project))
}

// RunnerSA is the runner VM service account e-mail.
func (f *Facts) RunnerSA() string {
	return f.Get("JOBVM_RUNNER_SA", fmt.Sprintf("%s-runner@%s.iam.gserviceaccount.com", f.Name, f.Project))
}

// Queue is the full Cloud Tasks queue name. With queue shards
// (JOBVM_TASKS_QUEUE is a comma-separated list, Terraform
// tasks_queue_shards) it is the first queue: the shards have the same
// settings and the same IAM grants.
func (f *Facts) Queue() string {
	q := f.Get("JOBVM_TASKS_QUEUE", fmt.Sprintf("projects/%s/locations/%s/queues/%s-tasks", f.Project, f.Region, f.Name))
	first, _, _ := strings.Cut(q, ",")
	return strings.TrimSpace(first)
}

// Queues returns all task queues of the controller (JOBVM_TASKS_QUEUE has
// one queue for each shard). The module adds a random suffix to the queue
// names, so the default NAME-tasks is only a guess for a controller with
// no such variable.
func (f *Facts) Queues() []string {
	var out []string
	for _, q := range strings.Split(f.Get("JOBVM_TASKS_QUEUE", ""), ",") {
		if q = strings.TrimSpace(q); q != "" {
			out = append(out, q)
		}
	}
	if len(out) == 0 {
		out = []string{f.Queue()}
	}
	return out
}

// ControllerURL is the URL that GitHub and Cloud Tasks call.
func (f *Facts) ControllerURL() string {
	if u := f.Get("JOBVM_SERVICE_URL", ""); u != "" {
		return u
	}
	if f.Service != nil {
		return f.Service.URI
	}
	return ""
}

// URLs returns all known controller URLs.
func (f *Facts) URLs() []string {
	var out []string
	if f.Service != nil {
		out = append(out, f.Service.URLs...)
		out = append(out, f.Service.URI)
	}
	if u := f.Get("JOBVM_SERVICE_URL", ""); u != "" {
		out = append(out, u)
	}
	return out
}

// Discover reads the Cloud Run service and the optional Terraform state.
func Discover(ctx context.Context, api API, o provider.DoctorOptions) *Facts {
	f := &Facts{Name: o.Name, Project: o.Project, Region: o.Region,
		Env: map[string]string{}, Secrets: map[string]SecretRef{}, Params: o.Params}
	if f.Params == nil {
		f.Params = map[string]string{}
	}
	var svc Service
	u := fmt.Sprintf("%sprojects/%s/locations/%s/services/%s", runAPI, f.Project, f.Region, f.ServiceName())
	if err := api.Get(ctx, u, &svc); err != nil {
		f.ServiceErr = err
	} else {
		f.Service = &svc
		if len(svc.Template.Containers) > 0 {
			for _, e := range svc.Template.Containers[0].Env {
				if e.ValueSource != nil && e.ValueSource.SecretKeyRef.Secret != "" {
					f.Secrets[e.Name] = SecretRef{Secret: e.ValueSource.SecretKeyRef.Secret, Version: e.ValueSource.SecretKeyRef.Version}
				} else {
					f.Env[e.Name] = e.Value
				}
			}
			f.origin = &originCache{o: newOrigin(f.Get(OriginEnv, ""), f.Get(OriginSinceEnv, ""))}
			delete(f.Env, OriginEnv) // only Origin() has it
		}
	}
	if o.TerraformDir != "" {
		f.TFDir = o.TerraformDir
		var path string
		if path, f.TFRemote = stateFile(o.TerraformDir); f.TFRemote == "" {
			f.TFOutputs, f.TFLocked, f.TFErr = readTFState(path)
		}
	}
	return f
}

// reBackend finds a backend block or a cloud block that is not a comment:
// the type and the arguments.
var reBackend = regexp.MustCompile(`(?m)^[ \t]*(?:backend\s+"(\w+)"|(cloud))\s*\{([^{}]*)`)

// reBackendPath finds the path of a backend "local" when it is plain text.
var reBackendPath = regexp.MustCompile(`(?m)^\s*path\s*=\s*"([^"$%\\]+)"`)

// stateFile gives the place of the Terraform state of the folder dir: the
// path of a local state, or the type of a remote backend. After an init, it
// is in the data folder of Terraform, also with -backend-config. Before
// that, it comes from the .tf files. From the data folder it reads only the
// type and the path: the other values can be secret.
func stateFile(dir string) (path, remote string) {
	local := func(p string) string {
		if p == "" {
			p = "terraform.tfstate"
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		return p
	}
	data := os.Getenv("TF_DATA_DIR")
	if data == "" {
		data = ".terraform"
	}
	if !filepath.IsAbs(data) {
		data = filepath.Join(dir, data)
	}
	var st struct {
		Backend struct {
			Type   string `json:"type"`
			Config struct {
				Path any `json:"path"`
			} `json:"config"`
		} `json:"backend"`
	}
	if b, err := os.ReadFile(filepath.Join(data, "terraform.tfstate")); err == nil && json.Unmarshal(b, &st) == nil && st.Backend.Type != "" {
		if st.Backend.Type != "local" {
			return "", st.Backend.Type
		}
		p, _ := st.Backend.Config.Path.(string)
		return local(p), ""
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.tf"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		m := reBackend.FindSubmatch(b)
		if m == nil {
			continue
		}
		if t := string(m[1]) + string(m[2]); t != "local" {
			return "", t
		}
		if p := reBackendPath.FindSubmatch(m[3]); p != nil {
			return local(string(p[1])), ""
		}
	}
	return local(""), ""
}

// readTFState reads the non-sensitive outputs of a local state file. It
// skips sensitive outputs, so it never sees the setup token.
func readTFState(path string) (map[string]string, bool, error) {
	_, lerr := os.Stat(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock.info"))
	locked := lerr == nil
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, locked, err
	}
	var st struct {
		Outputs map[string]struct {
			Value     any  `json:"value"`
			Sensitive bool `json:"sensitive"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, locked, err
	}
	out := map[string]string{}
	for k, v := range st.Outputs {
		if v.Sensitive {
			continue
		}
		switch x := v.Value.(type) {
		case string:
			out[k] = x
		case nil:
			out[k] = ""
		default:
			j, _ := json.Marshal(x)
			out[k] = string(j)
		}
	}
	return out, locked, nil
}

func (f *Facts) secretPath(ref SecretRef) string {
	s := ref.Secret
	if !strings.HasPrefix(s, "projects/") {
		s = fmt.Sprintf("projects/%s/secrets/%s", f.Project, s)
	}
	return s
}

// accessSecret reads a secret value in memory. The caller must never print it.
func accessSecret(ctx context.Context, api API, path, version string) (string, error) {
	if version == "" {
		version = "latest"
	}
	var out struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := api.Get(ctx, secretsAPI+path+"/versions/"+url.PathEscape(version)+":access", &out); err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(out.Payload.Data)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Credential loads the controller's GitHub credential from Secret Manager.
func (f *Facts) Credential(ctx context.Context, api API) (provider.Credential, error) {
	if f.Service == nil {
		return provider.Credential{}, errors.New("no Cloud Run service")
	}
	if ref, ok := f.Secrets["JOBVM_GITHUB_APP"]; ok {
		src := "secret " + ref.Secret
		v, err := accessSecret(ctx, api, f.secretPath(ref), ref.Version)
		if err != nil {
			return provider.Credential{}, err
		}
		cfg, ok, err := setup.ParseAppConfig(v)
		if err != nil {
			return provider.Credential{Kind: "none", Source: src + " (not valid JSON)", AppPending: true}, nil
		}
		if !ok {
			return provider.Credential{Kind: "none", Source: src + " is empty; setup not done", AppPending: true}, nil
		}
		return provider.Credential{Kind: "app", Source: src, AppID: cfg.AppID, PrivateKey: []byte(cfg.PrivateKey)}, nil
	}
	if ref, ok := f.Secrets["GITHUB_APP_PRIVATE_KEY"]; ok {
		id, _ := strconv.ParseInt(f.Env["GITHUB_APP_ID"], 10, 64)
		v, err := accessSecret(ctx, api, f.secretPath(ref), ref.Version)
		if err != nil {
			return provider.Credential{}, err
		}
		return provider.Credential{Kind: "app", Source: "secret " + ref.Secret, AppID: id, PrivateKey: []byte(v)}, nil
	}
	if ref, ok := f.Secrets["GITHUB_TOKEN"]; ok {
		v, err := accessSecret(ctx, api, f.secretPath(ref), ref.Version)
		if err != nil {
			return provider.Credential{}, err
		}
		if v == "" {
			return provider.Credential{Kind: "none", Source: "secret " + ref.Secret + " is empty"}, nil
		}
		return provider.Credential{Kind: "token", Source: "secret " + ref.Secret, Token: v}, nil
	}
	if f.Env["GITHUB_TOKEN"] != "" {
		return provider.Credential{Kind: "token", Source: "plain env GITHUB_TOKEN", Token: f.Env["GITHUB_TOKEN"]}, nil
	}
	return provider.Credential{Kind: "none", Source: "no GitHub env on the service"}, nil
}

// StatusOK calls GET url/status without credentials.
func StatusOK(ctx context.Context, hc *http.Client, base string) (int, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/status", nil)
	if err != nil {
		return 0, 0, err
	}
	t := time.Now()
	progress.Say(ctx, "asks the controller")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, time.Since(t), err
	}
	resp.Body.Close()
	return resp.StatusCode, time.Since(t), nil
}

// GitLab returns the GitLab setting of the controller (JOBVM_GITLAB,
// preview), or nil when GitLab is off. A value that does not parse gives
// an empty setting: the checks then fail with a reason.
func (f *Facts) GitLab(api API) *provider.GitLabInstall {
	raw := f.Get("JOBVM_GITLAB", "")
	if raw == "" {
		return nil
	}
	var c struct {
		URL         string   `json:"url"`
		Projects    []string `json:"projects"`
		Groups      []string `json:"groups"`
		Unprotected bool     `json:"unprotected_runners"`
		Launch      bool     `json:"launch"`
		RotateDays  int      `json:"rotate_days"`
		SpotRetry   bool     `json:"spot_retry"`
		Install     string   `json:"install"`
		InstallID   string   `json:"install_id"`
		Prefix      string   `json:"token_secret_prefix"`
	}
	if json.Unmarshal([]byte(raw), &c) != nil {
		return &provider.GitLabInstall{}
	}
	g := &provider.GitLabInstall{URL: c.URL, Projects: c.Projects, Groups: c.Groups, Unprotected: c.Unprotected,
		Launch: c.Launch, RotateDays: c.RotateDays, SpotRetry: c.SpotRetry, Install: c.Install, InstallID: c.InstallID, TokenSecretPrefix: c.Prefix, Env: f.Get("JOBVM_ENV", "production")}
	_, g.WebhookSecret = f.Secrets["JOBVM_GITLAB_WEBHOOK_SECRET"]
	if ref, ok := f.Secrets["JOBVM_GITLAB_TOKEN"]; ok && !f.noSecrets() {
		g.Token = func(ctx context.Context) (string, error) {
			return accessSecret(ctx, api, f.secretPath(ref), ref.Version)
		}
	}
	g.TokenSecretHasValue = func(ctx context.Context, id string) (bool, error) {
		return secretHasValue(ctx, api, f.secretPath(SecretRef{Secret: id}))
	}
	if queue, _, _ := strings.Cut(f.Get("JOBVM_TASKS_QUEUE", ""), ","); queue != "" {
		g.Setup = func(ctx context.Context, body []byte) error {
			return f.enqueue(ctx, api, queue, "/tasks/gitlab-setup", body)
		}
	}
	return g
}

// secretHasValue tells if a secret exists and has an enabled version. It
// reads the version list (metadata), never a value. A secret with no
// enabled version (its version write failed, or the versions are
// disabled) gives false: the controller cannot read a token from it.
func secretHasValue(ctx context.Context, api API, path string) (bool, error) {
	var out struct {
		Versions []struct {
			Name string `json:"name"`
		} `json:"versions"`
	}
	err := api.Get(ctx, secretsAPI+path+"/versions?filter=state:ENABLED&pageSize=1", &out)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(out.Versions) > 0, nil
}

// enqueue puts one HTTP task to the controller into the queue, with the
// OIDC token of the controller service account, as the controller makes
// its own tasks (providers/gcp/tasks.go). It is the only write of the
// doctor API client; jobvm setup gitlab calls it after --yes.
func (f *Facts) enqueue(ctx context.Context, api API, queue, path string, body []byte) error {
	aud := f.Get("JOBVM_SERVICE_URL", "")
	base := f.Get("JOBVM_TASKS_URL", aud)
	sa := f.Get("JOBVM_TASKS_SA", "")
	if aud == "" || sa == "" {
		return errors.New("the controller has no JOBVM_SERVICE_URL or no JOBVM_TASKS_SA")
	}
	task := map[string]any{"task": map[string]any{"httpRequest": map[string]any{
		"url":        strings.TrimRight(base, "/") + path,
		"httpMethod": "POST",
		"headers":    map[string]string{"Content-Type": "application/json"},
		"body":       base64.StdEncoding.EncodeToString(body),
		"oidcToken":  map[string]string{"serviceAccountEmail": sa, "audience": aud},
	}}}
	var out struct {
		Name string `json:"name"`
	}
	return api.Post(ctx, tasksAPI+queue+"/tasks", task, &out)
}
