// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package setup creates the GitHub App for an install with the GitHub App
// manifest flow. The operator opens the setup_url output
// (/setup#token=...), clicks one button on GitHub, and the controller
// stores the App credentials in Secret Manager.
//
// The setup token never goes into a URL query. The token is in the URL
// fragment (after #). A browser does not send the fragment to the server,
// so the token is not in the Cloud Run request log. A script on the page
// sends the token in a POST body to /setup/session. The answer sets a
// short-lived session cookie (an HMAC of the token, not the token) and
// removes the fragment from the browser history. Without a script, the
// page has a field for the token. See docs/github-apps.md, "The setup page".
package setup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/firstjob"
	"github.com/jobvm/cli/internal/pagestyle"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AppConfig is the GitHub App data that the controller needs.
// The controller keeps a JSON list of them in one Secret Manager secret
// (the old format, one JSON object, is still read).
type AppConfig struct {
	Name          string `json:"name,omitempty"` // credential name in the pool: jobvm-1, jobvm-2, ...
	AppID         int64  `json:"app_id"`
	Slug          string `json:"slug"`
	PrivateKey    string `json:"private_key"`
	WebhookSecret string `json:"webhook_secret"`
	Owner         string `json:"owner"`
}

// Store saves the result of the setup.
type Store interface {
	SaveApp(ctx context.Context, cfg AppConfig) error
}

// AppsStore is a Store that keeps the full list of Apps. The setup flow
// needs it to add a second App. LoadApps reads the stored list, so that
// two controller instances do not lose an App.
type AppsStore interface {
	Store
	LoadApps(ctx context.Context) ([]AppConfig, error)
	SaveApps(ctx context.Context, apps []AppConfig) error
}

// Page modes (JOBVM_SETUP_PAGE, the Terraform variable setup_page).
const (
	// PageAuto: the page is on until the first App exists.
	PageAuto = "auto"
	// PageOn: the page stays on after the first App (to add an App).
	PageOn = "on"
	// PageOff: the page is off.
	PageOff = "off"
)

// TokenLifetime is the life of a setup token without a stated expiry
// (JOBVM_SETUP_TOKEN_EXPIRES): the controller counts it from its start.
// The Terraform module sets the expiry to 24 h after the token creation.
const TokenLifetime = 24 * time.Hour

// sessionLifetime is the life of the session cookie of the setup page.
const sessionLifetime = 30 * time.Minute

const sessionCookie = "jobvm_setup"

// ReopenHelp tells how to open the setup page again. The docs have the
// same text (docs/github-apps.md, "Open the setup page again"). DIR is
// the folder of main.tf.
const ReopenHelp = `To open it again: set setup_page = "on" in the jobvm module block (only to add an App), then run ` +
	`"terraform -chdir=DIR apply -replace='module.jobvm.random_password.setup_token[0]'" (or tofu). This makes a new token that is valid for 24 h. ` +
	`Then open the new setup_url output.`

// Handler serves /setup, /setup/session and /setup/callback.
type Handler struct {
	Token      string // the setup token; empty disables the setup pages
	ServiceURL string // https://... of the webhook controller
	// CallbackURL is the base URL of /setup/callback when the manifest
	// form starts on another origin (the IAP console service,
	// JOBVM_ROLE=console). Empty: ServiceURL.
	CallbackURL string
	AppName     string // GitHub App name; must be unique on GitHub
	// Where tells where the runner VMs run, for the App description.
	// Empty: WhereGCP.
	Where      string
	APIURL     string // https://api.github.com when empty
	WebURL     string // https://github.com when empty
	Store      Store
	Configured func() bool // true when an App exists already
	// OnDone gets the new App after the save and after OnChange. Then
	// the controller uses the webhook secret of the App. Optional.
	OnDone func(AppConfig)
	// Apps returns the Apps in use now. The handler uses it when the Store
	// cannot load the list. Optional.
	Apps func() []AppConfig
	// OnChange gets the full list after an App is added: reload the
	// credential pool with it. Optional.
	OnChange func([]AppConfig)
	HTTP     *http.Client
	Log      *slog.Logger
	// LoadTimeout limits the read of the App list for the setup page; 0:
	// DefaultLoadTimeout. The callback has no such limit: it must save a
	// new App.
	LoadTimeout time.Duration

	// Owners are the allowed owners (JOBVM_ALLOWED_OWNERS). The page
	// selects the owner from this list, and the callback refuses an App
	// of another account. Empty: the operator types the owner.
	Owners []string
	// Page is PageAuto (also when empty), PageOn or PageOff.
	Page string
	// Expires is the end of the setup token. Zero: no end (tests).
	Expires time.Time
	// Perms selects the App permissions (runner scope).
	Perms PermOptions
	// PushEvent adds "push" to default_events when contents: read is
	// selected (cache_prewarm).
	PushEvent bool
	// OwnerType returns "Organization" or "User" for an account. Nil: an
	// anonymous GET /users/NAME on the GitHub API.
	OwnerType func(ctx context.Context, owner string) (string, error)
	Now       func() time.Time // tests
	// Env is the env of the install (JOBVM_ENV), for the label of the first
	// workflow.
	Env string

	addMu sync.Mutex // serializes add + OnChange inside this process
}

// DefaultLoadTimeout limits the read of the App list for the setup page.
// Without it, the page waited 60 s when Secret Manager was down: the
// client retries Unavailable until its own deadline (bug 27, stress test
// part 3).
const DefaultLoadTimeout = 10 * time.Second

// Routes adds the setup routes to mux.
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /setup", h.start)
	mux.HandleFunc("POST /setup/session", h.session)
	mux.HandleFunc("GET /setup/callback", h.callback)
	mux.HandleFunc("GET /setup/workflow", h.workflow)
}

// repoRE is the name of a GitHub repository, envRE an env of an install.
var (
	repoRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	envRE  = regexp.MustCompile(`^[a-z0-9-]{0,63}$`)
)

// workflow serves GET /setup/workflow, the form after the App install: it
// goes to the page of GitHub that makes the first workflow file. It needs no
// session: it reads nothing of the install, and the target is always the
// GitHub host of the install.
func (h *Handler) workflow(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner, repo, env := q.Get("owner"), strings.TrimSpace(q.Get("repo")), q.Get("env")
	if o, name, ok := strings.Cut(repo, "/"); ok && strings.EqualFold(o, owner) {
		repo = name // the user typed OWNER/REPO
	}
	if !ownerRE.MatchString(owner) || !repoRE.MatchString(repo) || strings.Trim(repo, ".") == "" || !envRE.MatchString(env) {
		h.render(w, http.StatusBadRequest, pageData{Message: "The repository name is not valid. Go back, and type the name with no owner, for example my-app."})
		return
	}
	h.headers(w)
	http.Redirect(w, r, firstjob.URL(h.web(), owner, repo, env), http.StatusSeeOther)
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Handler) web() string {
	if h.WebURL != "" {
		return strings.TrimRight(h.WebURL, "/")
	}
	return "https://github.com"
}

func (h *Handler) api() string {
	if h.APIURL != "" {
		return strings.TrimRight(h.APIURL, "/")
	}
	return "https://api.github.com"
}

func (h *Handler) mac(msg string) string {
	m := hmac.New(sha256.New, []byte(h.Token))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// stateCookie keeps the random part of the state of the last form in the
// browser. The callback needs it, and clears it.
const stateCookie = "jobvm_setup_state"

// stateLifetime is the time between the form and the callback.
const stateLifetime = time.Hour

// newState returns a state for one form and the cookie that goes with it
// (F-08 of the security review of 2026-11-27). The state is
// EXPIRY.NONCE.MAC. NONCE is random for each form; MAC binds the expiry,
// the nonce and the session cookie value with the setup token. GitHub
// sends the state back in the query of the callback, so the request log
// keeps it. The callback also needs the session cookie and the nonce
// cookie of the same browser, and the nonce cookie is good for one
// callback. Each controller instance can check the state without shared
// memory.
func (h *Handler) newState(session string) (string, *http.Cookie) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on Linux
	}
	nonce := hex.EncodeToString(b[:])
	exp := h.now().Add(stateLifetime)
	if !h.Expires.IsZero() && h.Expires.Before(exp) {
		exp = h.Expires
	}
	e := strconv.FormatInt(exp.Unix(), 10)
	st := e + "." + nonce + "." + h.mac("jobvm-setup-state|"+e+"|"+nonce+"|"+session)
	return st, h.cookie(stateCookie, nonce, exp)
}

// cookie returns a setup cookie: path /setup, HttpOnly, SameSite=Lax
// (the browser sends it on the redirect from GitHub).
func (h *Handler) cookie(name, value string, exp time.Time) *http.Cookie {
	base := h.ServiceURL
	if h.CallbackURL != "" {
		base = h.CallbackURL
	}
	return &http.Cookie{Name: name, Value: value, Path: "/setup", Expires: exp, HttpOnly: true,
		Secure: strings.HasPrefix(base, "https://"), SameSite: http.SameSiteLaxMode}
}

// validState checks the state of the callback against the cookies of the
// request.
func (h *Handler) validState(r *http.Request) bool {
	parts := strings.Split(r.URL.Query().Get("state"), ".")
	if len(parts) != 3 {
		return false
	}
	e, nonce, sig := parts[0], parts[1], parts[2]
	n, err := strconv.ParseInt(e, 10, 64)
	if err != nil || !h.now().Before(time.Unix(n, 0)) {
		return false
	}
	nc, err := r.Cookie(stateCookie)
	if err != nil || subtle.ConstantTimeCompare([]byte(nc.Value), []byte(nonce)) != 1 {
		return false
	}
	sc, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sig), []byte(h.mac("jobvm-setup-state|"+e+"|"+nonce+"|"+sc.Value))) == 1
}

// expired tells if the setup token has ended.
func (h *Handler) expired() bool { return !h.Expires.IsZero() && !h.now().Before(h.Expires) }

// off returns the reason when the setup page is off, or "".
func (h *Handler) off() string {
	switch {
	case h.Token == "":
		return "The setup page is off: this controller has no setup token."
	case h.Page == PageOff:
		return "The setup page is off (setup_page = \"off\")."
	case h.expired():
		return "The setup token expired at " + h.Expires.UTC().Format(time.RFC3339) + "."
	case h.Page != PageOn && h.Configured != nil && h.Configured():
		return "JobVM has a GitHub App, so the setup page is off. To run jobs of more repositories, install the App on them in GitHub (the settings of the account, Applications)."
	}
	return ""
}

// sessionValue returns the cookie value for a session that ends at exp.
func (h *Handler) sessionValue(exp time.Time) string {
	e := strconv.FormatInt(exp.Unix(), 10)
	return e + "." + h.mac("jobvm-setup-session|"+e)
}

func (h *Handler) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || h.Token == "" {
		return false
	}
	e, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	n, err := strconv.ParseInt(e, 10, 64)
	if err != nil || !h.now().Before(time.Unix(n, 0)) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sig), []byte(h.mac("jobvm-setup-session|"+e))) == 1
}

var ownerRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// allowed tells if owner is in Owners (an empty list allows all).
func (h *Handler) allowed(owner string) bool {
	if len(h.Owners) == 0 {
		return true
	}
	for _, o := range h.Owners {
		if strings.EqualFold(o, owner) {
			return true
		}
	}
	return false
}

// Manifest returns the GitHub App manifest of the first App.
func (h *Handler) Manifest() map[string]any { return h.manifestFor(1, h.Perms) }

// AppNameMax is the maximum length of a GitHub App name (a GitHub limit).
const AppNameMax = 34

// appNameHash is the number of hex characters of the hash in a cut name.
const appNameHash = 6

// FitAppName returns name when it has AppNameMax characters or fewer.
// Else it cuts name and adds "-" and 6 hex characters of the SHA-256 of
// the full name. Two long names with the same first characters (for
// example two long project IDs) so get two different App names. The
// result has AppNameMax characters or fewer.
func FitAppName(name string) string {
	if len(name) <= AppNameMax {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	head := strings.TrimRight(name[:AppNameMax-1-appNameHash], " -")
	return head + "-" + hex.EncodeToString(sum[:])[:appNameHash]
}

// appName returns the GitHub App name for App number n. GitHub App names
// are unique on GitHub, so App 2 and later get the suffix "jobvm-<n>".
// FitAppName keeps the name in the GitHub limit.
func (h *Handler) appName(n int) string {
	if n <= 1 {
		return FitAppName(h.AppName)
	}
	return FitAppName(fmt.Sprintf("%s jobvm-%d", h.AppName, n))
}

// AppHomepage is the homepage URL of the App (the manifest "url").
const AppHomepage = "https://jobvm.dev"

// The values of Handler.Where.
const (
	WhereGCP     = "in your own Google Cloud project"
	WhereHomelab = "on your own Incus host"
)

// appDescription returns the App description of App number n. The text
// tells what the App does, what data it reads and where the runners run,
// and it ends with the URL of the docs page of the Apps. GitHub shows it
// on the App page (a study).
func (h *Handler) appDescription(n int, perms PermOptions) string {
	if n > 1 {
		return "More GitHub API rate limit for JobVM (App " + strconv.Itoa(n) + "). It gets no webhooks."
	}
	where := h.Where
	if where == "" {
		where = WhereGCP
	}
	reads := "It reads job, workflow and repository data, and the JobVM config and workflow files."
	if perms.NoRepoFiles {
		reads = "It reads job, workflow and repository data. It does not read repository files."
	}
	return "Runs each GitHub Actions job on a new short-lived VM " + where + ". " + reads +
		" Docs: " + docsurl.URL("docs/github-apps.md")
}

// manifestFor returns the manifest of App number n (1 is the first).
// Only the first App sends webhooks. The other Apps add rate-limit
// budget; their webhook is off, so that GitHub does not send each event
// two times. The permissions come from AppPermissions (permissions.go).
func (h *Handler) manifestFor(n int, perms PermOptions) map[string]any {
	base := strings.TrimRight(h.ServiceURL, "/")
	cb := strings.TrimRight(h.CallbackURL, "/")
	if cb == "" {
		cb = base
	}
	events := []string{"workflow_job", "workflow_run"}
	if h.PushEvent && !perms.NoRepoFiles {
		events = append(events, "push")
	}
	return map[string]any{
		"name":         h.appName(n),
		"url":          AppHomepage,
		"description":  h.appDescription(n, perms),
		"public":       false,
		"redirect_url": cb + "/setup/callback",
		"hook_attributes": map[string]any{
			"url":    base + "/webhook",
			"active": n <= 1,
		},
		// workflow_run: the run records of the insights (run.state,
		// server/runs.go). The "Actions" permission (read or write)
		// covers it. GitHub does not add an event to an App that exists:
		// an older App needs it by hand (docs/github-apps.md).
		"default_events":      events,
		"default_permissions": perms.ManifestPermissions(),
	}
}

// styleText is the text of the inline style element of the setup pages:
// the shared stylesheet and the rules of the setup pages.
const styleText = pagestyle.Base + `h1{margin-top:1rem}
.steps li{margin:.6rem 0}.choices{list-style:none;padding:0}.choices a{display:flex;align-items:center;min-height:var(--target);padding:.6rem .8rem;margin:.4rem 0;border:1px solid var(--border);border-radius:var(--radius);background:var(--surface);font-weight:600}
form p{display:flex;flex-wrap:wrap;gap:.6rem;align-items:flex-end}form label{flex:1 1 14rem}form label input{margin-top:.25rem}
.perms th{white-space:nowrap}.perms code{color:var(--fg)}.perms td{overflow-wrap:anywhere}
pre{overflow-x:auto;white-space:pre-wrap;word-break:break-all;background:var(--surface);padding:.6rem .8rem;border:1px solid var(--border);border-radius:var(--radius);margin:.5rem 0}pre code{background:none;border:0;padding:0}
@media (max-width:36rem){.perms tr{display:block;padding:.5rem 0;border-bottom:1px solid var(--border)}.perms :is(th,td){display:block;border:0;padding:.1rem 0}.perms th{white-space:normal}
form button,a.button{width:100%}}
`

const style = `<style>` + styleText + `</style>`

// logo is the brand logo above the main part of each setup page.
const logo = `<div class="logo" role="img" aria-label="JobVM">` + pagestyle.Logo + `</div>`

// unlockScript is the text of the inline script of the unlock page. It
// moves the token from the URL fragment into the form and sends it.
const unlockScript = `
(function(){var m=/(?:^#|&)token=([^&]+)/.exec(location.hash);
history.replaceState(null,"",location.pathname+location.search);
if(m){var f=document.getElementById("f");f.token.value=decodeURIComponent(m[1]);f.submit();}})();
`

// cspHash returns the CSP source of an inline element with this text.
func cspHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// The hashes come from the same strings as the pages, so they cannot
// drift from the page text.
var (
	styleHash  = cspHash(styleText)
	unlockHash = cspHash(unlockScript)
)

// csp returns the Content-Security-Policy of the setup pages. The pages
// load nothing. They have one inline style element and, on the unlock
// page, one inline script. A form posts to this origin or to the GitHub
// web origin (the App manifest).
func (h *Handler) csp() string {
	formAction := "'self'"
	if u, err := url.Parse(h.web()); err == nil && u.Scheme != "" && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host
	}
	return "default-src 'none'; script-src " + unlockHash + "; style-src " + styleHash +
		"; form-action " + formAction + "; base-uri 'none'; frame-ancestors 'none'"
}

var page = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark"><title>JobVM setup</title>` + style + `</head>
<body>` + logo + `<main><h1>JobVM setup</h1>
{{if .Message}}<p>{{.Message}}</p>{{end}}
{{if .Warn}}<p class="warn">{{.Warn}}</p>{{end}}
{{if .Help}}<p>{{.Help}}</p>{{end}}
{{if .Reopen}}<h2>Open the setup page again</h2>
{{if .HasApp}}<p>You need this only to add another GitHub App.</p>{{end}}
<ol class="steps">{{if .PageStep}}<li>In the <code>jobvm</code> module block, set <code>setup_page = "on"</code>.</li>{{end}}
<li>Make a new setup token. It is valid for 24 h:<pre><code>terraform -chdir=DIR apply -replace='module.jobvm.random_password.setup_token[0]'</code></pre>DIR is the folder of your <code>main.tf</code> (the default of <code>jobvm install</code> is <code>jobvm-install</code>). With OpenTofu, write <code>tofu</code> in place of <code>terraform</code>.</li>
<li>Open the new setup URL:<pre><code>terraform -chdir=DIR output -raw setup_url</code></pre></li></ol>{{end}}
{{if .DeleteLink}}<ol><li>Open <a href="{{.DeleteLink}}">{{.DeleteLink}}</a> and click "Delete GitHub App".</li>
<li>Sign in to GitHub as an owner of the correct organization.</li>
<li><a href="/setup">Start again</a>.</li></ol>{{end}}
{{if .Apps}}<p>GitHub Apps in use:</p><ul>{{range .Apps}}<li><code>{{.Name}}</code>: {{.Slug}} (ID {{.AppID}}, owner {{.Owner}})</li>{{end}}</ul>{{end}}
{{if .AddLink}}<p><a href="{{.AddLink}}">Add another GitHub App</a>. Each App has its own GitHub API rate limit.
An organization owner must click "Create" on GitHub.</p>{{end}}
{{if .Choices}}<p>Select the GitHub account of the App. The App is private: only this account can install it.</p>
<ul class="choices">{{range .Choices}}<li><a href="{{.Link}}">{{.Name}}</a></li>{{end}}</ul>{{end}}
{{if .AskOwner}}<form method="get" action="/setup">{{if .AddParam}}<input type="hidden" name="add" value="1">{{end}}
<p><label>GitHub organization <input name="owner" required pattern="[A-Za-z0-9][A-Za-z0-9-]{0,38}"></label>
<button type="submit">Next</button></p></form>
<p>Set <code>allowed_owners</code> in Terraform, and this page selects the organization for you.
For a personal account (not recommended: the App can then serve only the repositories of that account), use <a href="/setup?personal=1{{if .AddParam}}&amp;add=1{{end}}">this link</a>.</p>{{end}}
{{if .Form}}
{{if .Extra}}<p>This creates App number {{.Number}} (<code>{{.Name}}</code>) for {{if .Personal}}your personal account{{if .Owner}} <code>{{.Owner}}</code>{{end}}{{else}}the organization <code>{{.Owner}}</code>{{end}}.
It adds GitHub API rate limit. It gets no webhooks. GitHub asks an owner of the account to click "Create GitHub App": JobVM cannot do this step.</p>
{{else}}<p>This creates a private GitHub App for {{if .Personal}}your personal account{{if .Owner}} <code>{{.Owner}}</code>{{end}}{{else}}the organization <code>{{.Owner}}</code>{{end}}.
The App gets the "workflow_job" and "workflow_run" webhooks and can register self-hosted runners. Its key goes to Secret Manager in your project.</p>{{end}}
{{if .Personal}}<p class="warn">Sign in to GitHub as <code>{{if .Owner}}{{.Owner}}{{else}}the account that owns the repositories{{end}}</code> before you click.
A personal App cannot be installed on an organization.</p>
{{else}}<p class="warn">Sign in to GitHub as an owner of <code>{{.Owner}}</code> before you click.
If GitHub shows "404", the account is not an organization or you are not its owner.</p>{{end}}
<p>The App asks for these permissions:</p>
<table class="perms" aria-label="Permissions">{{range .Perms}}<tr><th scope="row"><code>{{.Name}}: {{.Level}}</code></th><td>{{.Why}}</td></tr>{{end}}</table>
{{if .FilesLink}}<p>{{if .NoFiles}}This App does not read repository files: the repository config, the matrix max-parallel cap, the optimizer, and the sticky disk save do not work.
<a href="{{.FilesLink}}">Ask for "contents: read"</a>.{{else}}You can leave out "contents: read". Then the repository config, the matrix max-parallel cap, the optimizer, and the sticky disk save do not work.
<a href="{{.FilesLink}}">Leave it out</a>.{{end}}</p>{{end}}
<form action="{{.Action}}" method="post">
<input type="hidden" name="manifest" value="{{.Manifest}}">
<button type="submit">Create the GitHub App</button>
</form>
{{end}}
{{if .Install}}<h2>Install the App</h2>
<p class="warn"><strong>Caution:</strong> do not install the App on "All repositories" of an account that has another JobVM install.
Two JobVM installs on the same repository both start a VM for the same job. One of the two VMs gets no job.</p>
<ol class="steps">
<li>Open the install page on GitHub:<br><a class="button" href="{{.Install}}">Install the App on GitHub</a></li>
<li>Select "Only select repositories".</li>
<li>Select {{if .Extra}}the same repositories as the first App{{else}}the repositories for this JobVM install{{end}}.</li>
<li>Click "Install".</li>
</ol>
{{if .Extra}}<p>JobVM uses the new App at once. A restart is not necessary.</p>{{else}}<h2>Run the first job</h2>
<form method="get" action="/setup/workflow"><input type="hidden" name="owner" value="{{.Owner}}"><input type="hidden" name="env" value="{{.Env}}">
<p><label>Repository of <code>{{.Owner}}</code> <input name="repo" required maxlength="140" autocapitalize="none" spellcheck="false" pattern="[A-Za-z0-9._\-\/]+"></label>
<button type="submit">Create the test workflow</button></p></form>
<p>GitHub opens a new file with a small test job. Read it, and click "Commit changes". The job then starts on a new VM.
For your own jobs, use <code>runs-on: {{.Label}}</code>.</p>{{end}}{{end}}
</main></body></html>`))

// unlock is the page that moves the token from the URL fragment into a
// POST body. The script runs only on this page.
var unlock = template.Must(template.New("u").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark"><title>JobVM setup</title>` + style + `</head>
<body>` + logo + `<main><h1>JobVM setup</h1>
{{if .}}<p class="warn" id="error" role="alert">{{.}}</p>{{end}}
<form id="f" method="post" action="/setup/session">
<p><label>Setup token <input type="password" name="token" autocomplete="off"{{if .}} aria-invalid="true" aria-describedby="error"{{end}} required></label>
<button type="submit">Open the setup page</button></p></form>
<p>Open the <code>setup_url</code> output in this browser: the page then reads the token from the address, and you do not type it.</p></main>
<script>` + unlockScript + `</script>
</body></html>`))

type choice struct{ Name, Link string }

type pageData struct {
	Message, Warn, Help, Owner, Action, Manifest, Install string
	// Reopen shows the steps that open the setup page again (ReopenHelp as a list).
	Reopen bool
	// HasApp: an App exists. render sets it and PageStep for Reopen.
	HasApp bool
	// PageStep shows the step setup_page = "on": the page is off for an
	// existing App or for setup_page = "off". An expired token before
	// the first App needs only a new token.
	PageStep           bool
	Form               bool
	Extra              bool // App number 2 or more
	Personal           bool // an App of a user account
	Number             int
	Name               string
	Apps               []AppConfig
	AddLink            string
	Choices            []choice
	AskOwner, AddParam bool
	Perms              []Permission
	FilesLink          string
	NoFiles            bool
	DeleteLink         string
	Env, Label         string // the first workflow, after the App install
}

func (h *Handler) headers(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", h.csp())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
}

func (h *Handler) render(w http.ResponseWriter, code int, d pageData) {
	if d.Reopen {
		d.HasApp = d.HasApp || len(d.Apps) > 0 || (h.Configured != nil && h.Configured())
		d.PageStep = d.HasApp || h.Page == PageOff
	}
	h.headers(w)
	w.WriteHeader(code)
	page.Execute(w, d)
}

func (h *Handler) renderUnlock(w http.ResponseWriter, code int, msg string) {
	h.headers(w)
	w.WriteHeader(code)
	unlock.Execute(w, msg)
}

// start serves GET /setup.
func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("token") {
		// The old link format. The request log has the token now.
		h.Log.Warn("setup: a request with the token in the URL query; the token is refused there")
		h.render(w, http.StatusBadRequest, pageData{
			Message: "This setup link has the old format: the token is in the address query, and the request log keeps the address. JobVM does not take the token there.",
			Help:    "Make a new token and use the new setup_url output (the token is after #).", Reopen: true})
		return
	}
	if why := h.off(); why != "" {
		h.render(w, http.StatusNotFound, pageData{Message: why, Reopen: true})
		return
	}
	if !h.validSession(r) {
		h.renderUnlock(w, http.StatusOK, "")
		return
	}
	h.main(w, r)
}

// session serves POST /setup/session: it checks the token from the form
// and sets the session cookie.
func (h *Handler) session(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		h.renderUnlock(w, http.StatusBadRequest, "The form is not valid.")
		return
	}
	if why := h.off(); why != "" {
		h.render(w, http.StatusNotFound, pageData{Message: why, Reopen: true})
		return
	}
	// Compare the MACs, not the values: a compare of two values with
	// different lengths ends at once and tells the length of the token.
	if !hmac.Equal([]byte(h.mac("jobvm-setup-token|"+strings.TrimSpace(r.PostForm.Get("token")))), []byte(h.mac("jobvm-setup-token|"+h.Token))) {
		h.renderUnlock(w, http.StatusForbidden, "The setup token is not valid. Use the setup_url output of the Terraform module.")
		return
	}
	h.headers(w)
	http.SetCookie(w, h.newSession())
	http.Redirect(w, r, "/setup", http.StatusSeeOther)
}

// newSession returns a new session cookie. The session ends after
// sessionLifetime, but not after the token.
func (h *Handler) newSession() *http.Cookie {
	exp := h.now().Add(sessionLifetime)
	if !h.Expires.IsZero() && h.Expires.Before(exp) {
		exp = h.Expires
	}
	return h.cookie(sessionCookie, h.sessionValue(exp), exp)
}

// main serves the setup page after the session check.
func (h *Handler) main(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner := q.Get("owner")
	personal := q.Get("personal") == "1"
	if owner != "" && !ownerRE.MatchString(owner) {
		h.render(w, http.StatusBadRequest, pageData{Message: "The owner name is not valid."})
		return
	}
	if owner != "" && !h.allowed(owner) {
		h.render(w, http.StatusBadRequest, pageData{Message: fmt.Sprintf("The account %q is not in allowed_owners (%s).", owner, strings.Join(h.Owners, ", ")),
			Help: "Add it to allowed_owners in Terraform and apply, or select an allowed account."})
		return
	}
	perms := h.Perms
	perms.NoRepoFiles = perms.NoRepoFiles || q.Get("contents") == "no"
	add := q.Get("add") == "1"

	n := 1
	var apps []AppConfig
	if h.Configured != nil && h.Configured() {
		var err error
		lt := h.LoadTimeout
		if lt <= 0 {
			lt = DefaultLoadTimeout
		}
		ctx, cancel := context.WithTimeout(r.Context(), lt)
		apps, err = h.current(ctx)
		cancel()
		if err != nil {
			h.Log.Error("setup: load apps", "err", err)
			h.render(w, http.StatusServiceUnavailable, pageData{Message: "JobVM could not read the list of GitHub Apps. Try again in some minutes."})
			return
		}
		_, canAdd := h.Store.(AppsStore)
		if !add {
			d := pageData{Message: "A GitHub App is configured already.", Apps: apps}
			if canAdd {
				v := url.Values{"add": {"1"}}
				if owner == "" && len(apps) > 0 {
					owner = apps[0].Owner
				}
				if owner != "" {
					v.Set("owner", owner)
				}
				d.AddLink = "/setup?" + v.Encode()
			}
			h.render(w, http.StatusOK, d)
			return
		}
		if !canAdd {
			h.render(w, http.StatusBadRequest, pageData{Message: "This store keeps one App only."})
			return
		}
		n, _ = strconv.Atoi(strings.TrimPrefix(nextName(apps), "jobvm-"))
		if n <= 1 { // the number 1 is only for the first App: it gets the webhooks
			n = len(apps) + 1
		}
	}

	// Select the account of the App.
	if owner == "" && !personal {
		switch {
		case len(h.Owners) == 1:
			owner = h.Owners[0]
		case len(h.Owners) > 1:
			d := pageData{Apps: apps}
			for _, o := range h.Owners {
				v := url.Values{"owner": {o}}
				if add {
					v.Set("add", "1")
				}
				d.Choices = append(d.Choices, choice{Name: o, Link: "/setup?" + v.Encode()})
			}
			h.render(w, http.StatusOK, d)
			return
		default:
			h.render(w, http.StatusOK, pageData{AskOwner: true, AddParam: add, Apps: apps})
			return
		}
	}
	if owner != "" && !personal {
		personal = h.ownerType(r.Context(), owner) == "User"
	}
	// runner_scope "auto": organization runners for an organization,
	// repository runners for a personal account (permissions.go).
	if personal {
		perms = perms.ForAccount("User")
	} else {
		perms = perms.ForAccount("Organization")
	}

	action := h.web() + "/settings/apps/new"
	if !personal {
		action = h.web() + "/organizations/" + url.PathEscape(owner) + "/settings/apps/new"
	}
	sc, _ := r.Cookie(sessionCookie) // main runs after validSession
	st, nc := h.newState(sc.Value)
	http.SetCookie(w, nc)
	action += "?state=" + url.QueryEscape(st)
	m, _ := json.Marshal(h.manifestFor(n, perms))
	d := pageData{Form: true, Owner: owner, Personal: personal, Action: action, Manifest: string(m),
		Extra: n > 1, Number: n, Name: nextName(apps), Apps: apps, Perms: perms.Selected(), NoFiles: perms.NoRepoFiles}
	if !h.Perms.NoRepoFiles {
		v := url.Values{}
		for k, vs := range q {
			if k != "contents" {
				v[k] = vs
			}
		}
		if owner != "" {
			v.Set("owner", owner)
		}
		if !perms.NoRepoFiles {
			v.Set("contents", "no")
		}
		d.FilesLink = "/setup?" + v.Encode()
	}
	h.render(w, http.StatusOK, d)
}

// ownerType returns "Organization", "User" or "" (not known).
func (h *Handler) ownerType(ctx context.Context, owner string) string {
	f := h.OwnerType
	if f == nil {
		f = h.lookupOwnerType
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t, err := f(ctx, owner)
	if err != nil {
		h.Log.Info("setup: account type not known; the page uses the organization form", "owner", owner, "err", err)
		return ""
	}
	return t
}

func (h *Handler) lookupOwnerType(ctx context.Context, owner string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.api()+"/users/"+url.PathEscape(owner), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "jobvm-controller")
	resp, err := h.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /users/%s: HTTP %d", owner, resp.StatusCode)
	}
	var out struct {
		Type string `json:"type"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	return out.Type, nil
}

func (h *Handler) client() *http.Client {
	if h.HTTP != nil {
		return h.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// deleteLink returns the GitHub page with "Delete GitHub App".
func (h *Handler) deleteLink(owner, ownerType, slug string) string {
	if ownerType == "Organization" {
		return h.web() + "/organizations/" + url.PathEscape(owner) + "/settings/apps/" + url.PathEscape(slug) + "/advanced"
	}
	return h.web() + "/settings/apps/" + url.PathEscape(slug) + "/advanced"
}

// callback serves GET /setup/callback: GitHub sends the browser back
// with the manifest code. The callback needs the page mode on (off), the
// session cookie, and the state of the last form of the same browser
// (F-08 of the security review of 2026-11-27).
func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if why := h.off(); why != "" {
		h.render(w, http.StatusNotFound, pageData{Message: why, Reopen: true})
		return
	}
	if !h.validSession(r) || !h.validState(r) {
		h.render(w, http.StatusForbidden, pageData{Message: "The setup state is not valid for this browser. Start again from the setup link in the same browser."})
		return
	}
	// The state is good for one callback.
	gone := h.cookie(stateCookie, "", time.Time{})
	gone.MaxAge = -1
	http.SetCookie(w, gone)
	code := q.Get("code")
	if code == "" || len(code) > 200 {
		h.render(w, http.StatusBadRequest, pageData{Message: "GitHub did not send a code."})
		return
	}
	cfg, ownerType, err := h.convert(r.Context(), code)
	if err != nil {
		h.Log.Error("setup: manifest conversion", "err", err)
		h.render(w, http.StatusBadGateway, pageData{Message: "GitHub did not accept the code. Start again from the setup link."})
		return
	}
	if !h.allowed(cfg.Owner) {
		// The App is on the wrong account, for example the personal
		// account of the operator. JobVM does not save it.
		h.Log.Warn("setup: App of an account that is not allowed; not saved", "app_id", cfg.AppID, "slug", cfg.Slug, "owner", cfg.Owner)
		h.render(w, http.StatusConflict, pageData{
			Message:    fmt.Sprintf("GitHub made the App %q on the account %q. That account is not in allowed_owners (%s), so JobVM did not save the App.", cfg.Slug, cfg.Owner, strings.Join(h.Owners, ", ")),
			Warn:       "The App is private: it cannot be installed on another account. Delete it and start again.",
			DeleteLink: h.deleteLink(cfg.Owner, ownerType, cfg.Slug)})
		return
	}
	h.addMu.Lock()
	apps, err := h.add(r.Context(), &cfg)
	if err != nil {
		h.addMu.Unlock()
		h.Log.Error("setup: save app", "err", err, "app_id", cfg.AppID)
		h.render(w, http.StatusInternalServerError, pageData{Message: fmt.Sprintf(
			"The App %q (ID %d) exists, but JobVM could not save its key. Delete the App on GitHub and start again.", cfg.Slug, cfg.AppID),
			DeleteLink: h.deleteLink(cfg.Owner, ownerType, cfg.Slug)})
		return
	}
	h.Log.Info("setup: GitHub App created", "app_id", cfg.AppID, "slug", cfg.Slug, "owner", cfg.Owner, "name", cfg.Name, "apps", len(apps))
	if h.OnChange != nil {
		h.OnChange(apps)
	}
	h.addMu.Unlock()
	if h.OnDone != nil {
		h.OnDone(cfg)
	}
	install := h.web() + "/apps/" + url.PathEscape(cfg.Slug) + "/installations/new"
	d := pageData{Message: fmt.Sprintf("The GitHub App %q (%s) is ready.", cfg.Slug, cfg.Name),
		Install: install, Extra: len(apps) > 1, Apps: apps, Owner: cfg.Owner, Env: h.Env, Label: firstjob.Label(h.Env)}
	if h.Page != PageOn {
		d.Help, d.Reopen = "The setup page is off from now on.", true
	}
	h.render(w, http.StatusOK, d)
}

// current returns the stored list of Apps, or the list in use.
func (h *Handler) current(ctx context.Context) ([]AppConfig, error) {
	if s, ok := h.Store.(AppsStore); ok {
		return s.LoadApps(ctx)
	}
	if h.Apps != nil {
		return h.Apps(), nil
	}
	return nil, nil
}

// add names the new App and saves the list. It returns the new list.
func (h *Handler) add(ctx context.Context, cfg *AppConfig) ([]AppConfig, error) {
	s, ok := h.Store.(AppsStore)
	if !ok {
		cfg.Name = "jobvm-1"
		return []AppConfig{*cfg}, h.Store.SaveApp(ctx, *cfg)
	}
	apps, err := s.LoadApps(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if a.AppID == cfg.AppID { // a second callback for the same App
			cfg.Name = a.Name
			return apps, nil
		}
	}
	cfg.Name = nextName(apps)
	apps = append(apps, *cfg)
	return apps, s.SaveApps(ctx, apps)
}

// nextName returns the first free name jobvm-<n>.
func nextName(apps []AppConfig) string {
	used := map[string]bool{}
	for _, a := range apps {
		used[a.Name] = true
	}
	for n := 1; ; n++ {
		if name := "jobvm-" + strconv.Itoa(n); !used[name] {
			return name
		}
	}
}

func (h *Handler) convert(ctx context.Context, code string) (AppConfig, string, error) {
	u := h.api() + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(nil))
	if err != nil {
		return AppConfig{}, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "jobvm-controller")
	resp, err := h.client().Do(req)
	if err != nil {
		return AppConfig{}, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return AppConfig{}, "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		PEM           string `json:"pem"`
		WebhookSecret string `json:"webhook_secret"`
		Owner         struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return AppConfig{}, "", err
	}
	if out.ID == 0 || out.PEM == "" || out.WebhookSecret == "" {
		return AppConfig{}, "", errors.New("conversion answer has no id, pem or webhook_secret")
	}
	return AppConfig{AppID: out.ID, Slug: out.Slug, PrivateKey: out.PEM, WebhookSecret: out.WebhookSecret, Owner: out.Owner.Login}, out.Owner.Type, nil
}

// ParseAppConfig reads the JSON from the secret and returns the first
// App. An empty, "{}" or "[]" value gives ok=false.
func ParseAppConfig(s string) (cfg AppConfig, ok bool, err error) {
	apps, err := ParseAppConfigs(s)
	if err != nil || len(apps) == 0 {
		return AppConfig{}, false, err
	}
	return apps[0], true, nil
}

// ParseAppConfigs reads the JSON from the secret: a list of Apps, or one
// App (the format before several Apps). An App with no name gets
// jobvm-<n>, n is its position. An empty, "{}" or "[]" value gives no Apps.
func ParseAppConfigs(s string) ([]AppConfig, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" || s == "[]" || s == "null" {
		return nil, nil
	}
	var apps []AppConfig
	if strings.HasPrefix(s, "[") {
		if err := json.Unmarshal([]byte(s), &apps); err != nil {
			return nil, err
		}
	} else {
		var one AppConfig
		if err := json.Unmarshal([]byte(s), &one); err != nil {
			return nil, err
		}
		apps = []AppConfig{one}
	}
	seen := map[string]bool{}
	for i := range apps {
		if apps[i].AppID == 0 || apps[i].PrivateKey == "" {
			return nil, fmt.Errorf("app config %d has no app_id or private_key", i+1)
		}
		if apps[i].Name == "" {
			apps[i].Name = "jobvm-" + strconv.Itoa(i+1)
		}
		if seen[apps[i].Name] {
			return nil, fmt.Errorf("app config name %q is not unique", apps[i].Name)
		}
		seen[apps[i].Name] = true
	}
	return apps, nil
}

// EncodeAppConfigs returns the JSON list for the secret.
func EncodeAppConfigs(apps []AppConfig) ([]byte, error) {
	if apps == nil {
		apps = []AppConfig{}
	}
	return json.Marshal(apps)
}
