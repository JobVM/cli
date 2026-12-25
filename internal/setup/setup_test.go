// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type memStore struct{ saved []AppConfig }

func (m *memStore) SaveApp(_ context.Context, c AppConfig) error {
	m.saved = append(m.saved, c)
	return nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// client drives the setup pages like a browser: it keeps the session
// cookie (cookie) and the other cookies of the answers (jar).
type client struct {
	t      *testing.T
	mux    *http.ServeMux
	cookie *http.Cookie
	jar    map[string]*http.Cookie
}

func newClient(t *testing.T, h *Handler) *client {
	mux := http.NewServeMux()
	h.Routes(mux)
	return &client{t: t, mux: mux, jar: map[string]*http.Cookie{}}
}

func (c *client) get(u string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", u, nil)
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	for _, ck := range c.jar {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.mux.ServeHTTP(rec, req)
	c.keep(rec.Result().Cookies())
	return rec
}

// keep stores the cookies of an answer, as a browser does.
func (c *client) keep(cks []*http.Cookie) {
	for _, ck := range cks {
		gone := ck.MaxAge < 0
		switch {
		case ck.Name == sessionCookie && gone:
			c.cookie = nil
		case ck.Name == sessionCookie:
			c.cookie = ck
		case gone:
			delete(c.jar, ck.Name)
		default:
			c.jar[ck.Name] = ck
		}
	}
}

// formState loads the setup page u and returns the state of its form.
func (c *client) formState(u string) string {
	c.t.Helper()
	rec := c.get(u)
	action, _ := formOf(c.t, rec.Body.String())
	return action.Query().Get("state")
}

// login posts the token to /setup/session and keeps the cookie.
func (c *client) login(token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/setup/session", strings.NewReader(url.Values{"token": {token}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	c.mux.ServeHTTP(rec, req)
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == sessionCookie {
			c.cookie = ck
		}
	}
	return rec
}

func formOf(t *testing.T, body string) (*url.URL, map[string]any) {
	t.Helper()
	m := regexp.MustCompile(`action="(https?://[^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no form: %s", body)
	}
	action, _ := url.Parse(html.UnescapeString(m[1]))
	mf := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(body)
	var manifest map[string]any
	if err := json.Unmarshal([]byte(html.UnescapeString(mf[1])), &manifest); err != nil {
		t.Fatal(err)
	}
	return action, manifest
}

func perms(m map[string]any) map[string]any { return m["default_permissions"].(map[string]any) }

func ghConversion(owner, ownerType string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/app-manifests/abc123/conversions" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{
			"id": 42, "slug": "jobvm-p", "pem": "-----BEGIN RSA PRIVATE KEY-----", "webhook_secret": "whs",
			"owner": map[string]any{"login": owner, "type": ownerType},
		})
	}))
}

func TestManifestFlow(t *testing.T) {
	gh := ghConversion("acme", "Organization")
	defer gh.Close()

	store := &memStore{}
	var done *AppConfig
	var calls []string
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: gh.URL, WebURL: "https://github.example", Store: store,
		Configured: func() bool { return done != nil },
		OnDone:     func(c AppConfig) { done = &c; calls = append(calls, "done") },
		OnChange:   func([]AppConfig) { calls = append(calls, "change") },
		Log:        quiet(),
		Owners:     []string{"acme"},
		OwnerType:  func(context.Context, string) (string, error) { return "Organization", nil },
		Expires:    time.Now().Add(TokenLifetime),
	}
	c := newClient(t, h)

	// The token never goes in the URL query.
	if rec := c.get("/setup?token=tok"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "old format") {
		t.Errorf("token in the query: %d %s", rec.Code, rec.Body)
	}
	// Without a session: the page that moves the token from the fragment
	// into a POST body. It has no manifest.
	rec := c.get("/setup")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `action="/setup/session"`) ||
		!strings.Contains(rec.Body.String(), "location.hash") || strings.Contains(rec.Body.String(), "manifest") {
		t.Fatalf("unlock page: %d %s", rec.Code, rec.Body)
	}
	if rec := c.login("bad"); rec.Code != 403 || c.cookie != nil {
		t.Errorf("bad token: %d", rec.Code)
	}
	rec = c.login("tok")
	if rec.Code != http.StatusSeeOther || c.cookie == nil || strings.Contains(c.cookie.Value, "tok") ||
		!c.cookie.HttpOnly || !c.cookie.Secure || c.cookie.Path != "/setup" {
		t.Fatalf("login: %d %+v", rec.Code, c.cookie)
	}
	if rec := c.get("/setup?owner=bad/owner"); rec.Code != 400 {
		t.Errorf("bad owner: %d", rec.Code)
	}
	if rec := c.get("/setup?owner=other"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not in allowed_owners") {
		t.Errorf("owner not allowed: %d %s", rec.Code, rec.Body)
	}
	// The page takes the owner from allowed_owners: no &owner= by hand.
	rec = c.get("/setup")
	if rec.Code != 200 {
		t.Fatalf("start: %d", rec.Code)
	}
	body := rec.Body.String()
	action, manifest := formOf(t, body)
	if action.Host != "github.example" || action.Path != "/organizations/acme/settings/apps/new" {
		t.Errorf("action %s", action)
	}
	if manifest["redirect_url"] != "https://ctl.example/setup/callback" ||
		manifest["hook_attributes"].(map[string]any)["url"] != "https://ctl.example/webhook" {
		t.Errorf("manifest %v", manifest)
	}
	// The default scope is repository runners: administration, no
	// organization runner permission.
	want := map[string]any{"actions": "write", "administration": "write", "checks": "write", "contents": "read", "metadata": "read"}
	if p := perms(manifest); fmt.Sprint(p) != fmt.Sprint(want) {
		t.Errorf("permissions %v, want %v", p, want)
	}
	if !strings.Contains(body, "administration: write") || !strings.Contains(body, "Leave it out") {
		t.Errorf("the page must list the permissions with the reasons: %s", body)
	}
	// workflow_run for the run records (run.state). The "Actions" read
	// permission covers it; the App has "actions: write".
	if ev := fmt.Sprint(manifest["default_events"]); ev != "[workflow_job workflow_run]" {
		t.Errorf("events %s", ev)
	}
	state := action.Query().Get("state")
	if strings.Contains(action.String(), "tok") && state == "tok" {
		t.Error("the state must not be the token")
	}

	if rec := c.get("/setup/callback?code=abc123&state=wrong"); rec.Code != 403 {
		t.Errorf("bad state: %d", rec.Code)
	}
	rec = c.get("/setup/callback?code=abc123&state=" + state)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "https://github.example/apps/jobvm-p/installations/new") ||
		!strings.Contains(rec.Body.String(), "jobvm/cpu=2") {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	// The install step tells the owner to select the repositories
	// (fault 4 of the M1 record in the end-to-end test results).
	for _, want := range []string{"Only select repositories", "the repositories for this JobVM install",
		"Two JobVM installs on the same repository", `class="button"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the install step has no %q", want)
		}
	}
	// The form for the first workflow needs no session and goes to GitHub.
	if !strings.Contains(rec.Body.String(), `action="/setup/workflow"`) || !strings.Contains(rec.Body.String(), `name="owner" value="acme"`) {
		t.Error("no form for the first workflow")
	}
	if len(store.saved) != 1 || store.saved[0].AppID != 42 || store.saved[0].WebhookSecret != "whs" || done == nil {
		t.Errorf("saved %+v", store.saved)
	}
	// OnDone comes after OnChange: then the controller has the new
	// webhook secret, and OnDone can ask GitHub to send the ping again.
	if fmt.Sprint(calls) != "[change done]" {
		t.Errorf("calls %v, want [change done]", calls)
	}
	// After the first App, the page is off (setup_page "auto").
	if rec := c.get("/setup"); rec.Code != 404 || !strings.Contains(rec.Body.String(), "so the setup page is off") ||
		!strings.Contains(rec.Body.String(), "setup_token[0]") || !strings.Contains(html.UnescapeString(rec.Body.String()), `setup_page = "on"`) {
		t.Errorf("the page must be off after the first App: %d %s", rec.Code, rec.Body)
	}
	if rec := c.login("tok"); rec.Code != 404 {
		t.Errorf("login after the first App: %d", rec.Code)
	}
}

func TestOwnerChoice(t *testing.T) {
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", WebURL: "https://github.example",
		Store: &memStore{}, Log: quiet(), Owners: []string{"acme", "beta"},
		OwnerType: func(_ context.Context, o string) (string, error) {
			if o == "beta" {
				return "User", nil
			}
			return "Organization", nil
		}}
	c := newClient(t, h)
	c.login("tok")
	body := c.get("/setup").Body.String()
	if !strings.Contains(body, `href="/setup?owner=acme"`) || !strings.Contains(body, `href="/setup?owner=beta"`) || strings.Contains(body, "manifest") {
		t.Errorf("choice: %s", body)
	}
	// beta is a user account: the form of a personal App.
	body = c.get("/setup?owner=beta").Body.String()
	action, _ := formOf(t, body)
	if action.Path != "/settings/apps/new" || !strings.Contains(body, "Sign in to GitHub as <code>beta</code>") {
		t.Errorf("user account: %s %s", action, body)
	}

	// No allowed_owners: the page asks for the organization.
	h.Owners = nil
	body = c.get("/setup").Body.String()
	if !strings.Contains(body, `name="owner"`) || !strings.Contains(body, "personal=1") || strings.Contains(body, "manifest") {
		t.Errorf("ask owner: %s", body)
	}
	action, _ = formOf(t, c.get("/setup?owner=acme").Body.String())
	if action.Path != "/organizations/acme/settings/apps/new" {
		t.Errorf("typed owner: %s", action)
	}
	action, _ = formOf(t, c.get("/setup?personal=1").Body.String())
	if action.Path != "/settings/apps/new" {
		t.Errorf("personal: %s", action)
	}
}

// An App that GitHub made on the personal account of the operator (the
// wrong account) is not saved. The page tells how to delete it.
func TestWrongAccount(t *testing.T) {
	gh := ghConversion("alice", "User")
	defer gh.Close()
	store := &memStore{}
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", APIURL: gh.URL, WebURL: "https://github.example",
		Store: store, Log: quiet(), Owners: []string{"acme"}}
	h.OwnerType = func(context.Context, string) (string, error) { return "Organization", nil }
	c := newClient(t, h)
	c.login("tok")
	state := c.formState("/setup")
	rec := c.get("/setup/callback?code=abc123&state=" + url.QueryEscape(state))
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || len(store.saved) != 0 ||
		!strings.Contains(body, "https://github.example/settings/apps/jobvm-p/advanced") || !strings.Contains(body, `href="/setup"`) {
		t.Errorf("wrong account: %d saved %d %s", rec.Code, len(store.saved), body)
	}
}

func TestTokenExpiry(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", WebURL: "https://github.example",
		Store: &memStore{}, Log: quiet(), Owners: []string{"acme"},
		OwnerType: func(context.Context, string) (string, error) { return "Organization", nil },
		Expires:   now.Add(time.Hour), Now: func() time.Time { return now }}
	c := newClient(t, h)
	c.login("tok")
	// The session ends with the token: 30 minutes, but not after Expires.
	if c.cookie == nil || !c.cookie.Expires.Equal(now.Add(sessionLifetime)) {
		t.Fatalf("cookie %+v", c.cookie)
	}
	if rec := c.get("/setup"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Create the GitHub App") {
		t.Fatalf("page: %d", rec.Code)
	}
	// The session ends after 30 minutes.
	now = now.Add(31 * time.Minute)
	if body := c.get("/setup").Body.String(); !strings.Contains(body, "/setup/session") {
		t.Errorf("old session must not open the page: %s", body)
	}
	// A forged cookie does not open the page.
	c.cookie = &http.Cookie{Name: sessionCookie, Value: fmt.Sprintf("%d.%s", now.Add(time.Minute).Unix(), strings.Repeat("0", 64))}
	if body := c.get("/setup").Body.String(); !strings.Contains(body, "/setup/session") {
		t.Errorf("forged cookie: %s", body)
	}
	// After Expires, the token does not work.
	now = now.Add(time.Hour)
	rec := c.get("/setup")
	if body := rec.Body.String(); rec.Code != 404 || !strings.Contains(body, "expired") {
		t.Errorf("expired: %d %s", rec.Code, body)
	}
	// No App yet: the steps make a new token only. They do not tell to
	// set setup_page (that is for another App), and they name the folder.
	body := html.UnescapeString(rec.Body.String())
	for _, want := range []string{"terraform -chdir=DIR apply -replace='module.jobvm.random_password.setup_token[0]'", "terraform -chdir=DIR output -raw setup_url"} {
		if !strings.Contains(body, want) {
			t.Errorf("expired, no App: no %q in %s", want, body)
		}
	}
	if strings.Contains(body, "setup_page") || strings.Contains(body, "another GitHub App") {
		t.Errorf("expired, no App: the setup_page step: %s", body)
	}
	// With an App, the steps tell to set setup_page = "on".
	h.Configured = func() bool { return true }
	if body := html.UnescapeString(c.get("/setup").Body.String()); !strings.Contains(body, `set <code>setup_page = "on"</code>`) ||
		!strings.Contains(body, "only to add another GitHub App") {
		t.Errorf("expired, with an App: %s", body)
	}
	h.Configured = nil
	if rec := c.login("tok"); rec.Code != 404 {
		t.Errorf("login after expiry: %d", rec.Code)
	}
	if rec := c.get("/setup/callback?code=x&state=x"); rec.Code != 404 && rec.Code != 403 {
		t.Errorf("callback after expiry: %d", rec.Code)
	}
}

func TestPageModes(t *testing.T) {
	h := &Handler{Token: "tok", Page: PageOff, Store: &memStore{}, Log: quiet()}
	c := newClient(t, h)
	if rec := c.get("/setup"); rec.Code != 404 {
		t.Errorf("off: %d", rec.Code)
	}
	h.Page, h.Token = PageOn, ""
	if rec := c.get("/setup"); rec.Code != 404 {
		t.Errorf("no token: %d", rec.Code)
	}
}

func TestPermissionsByScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    PermOptions
		want string
	}{
		{"repo", ScopeOptions("repo", nil), "map[actions:write administration:write checks:write contents:read metadata:read]"},
		{"org", ScopeOptions("org", nil), "map[actions:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"org with a repository scale set", ScopeOptions("org", []bool{true}),
			"map[actions:write administration:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"repo with an organization scale set", ScopeOptions("repo", []bool{false}),
			"map[actions:write administration:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"org without repository files", PermOptions{OrgRunners: true, NoRepoFiles: true},
			"map[actions:write checks:write metadata:read organization_self_hosted_runners:write]"},
		{"zero value", PermOptions{}, "map[actions:write administration:write checks:write contents:read metadata:read]"},
	} {
		if got := fmt.Sprint(tc.o.ManifestPermissions()); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	for _, p := range AppPermissions {
		if p.Why == "" || (p.Level != "read" && p.Level != "write") {
			t.Errorf("permission %+v needs a reason and a level", p)
		}
	}

	// The page option leaves out "contents: read".
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", Store: &memStore{}, Log: quiet(),
		Owners: []string{"acme"}, Perms: ScopeOptions("org", nil),
		OwnerType: func(context.Context, string) (string, error) { return "Organization", nil }}
	c := newClient(t, h)
	c.login("tok")
	body := c.get("/setup?contents=no").Body.String()
	_, m := formOf(t, body)
	if p := perms(m); p["contents"] != nil || p["administration"] != nil || p["organization_self_hosted_runners"] != "write" {
		t.Errorf("org scope without contents: %v", p)
	}
	if !strings.Contains(body, "does not read repository files") {
		t.Errorf("page must tell what stops: %s", body)
	}
}

func TestParseAppConfig(t *testing.T) {
	if _, ok, err := ParseAppConfig("{}"); ok || err != nil {
		t.Error("{} must be empty")
	}
	if _, _, err := ParseAppConfig(`{"app_id":1}`); err == nil {
		t.Error("missing key must fail")
	}
	c, ok, err := ParseAppConfig(`{"app_id":1,"private_key":"k","webhook_secret":"w"}`)
	if !ok || err != nil || c.AppID != 1 {
		t.Errorf("%+v %v %v", c, ok, err)
	}
}

type memAppsStore struct {
	memStore
	apps []AppConfig
}

func (m *memAppsStore) LoadApps(context.Context) ([]AppConfig, error) {
	return append([]AppConfig(nil), m.apps...), nil
}
func (m *memAppsStore) SaveApps(_ context.Context, apps []AppConfig) error {
	m.apps = append([]AppConfig(nil), apps...)
	return nil
}
func TestParseAppConfigs(t *testing.T) {
	old := `{"app_id":1,"private_key":"k","webhook_secret":"w"}`
	apps, err := ParseAppConfigs(old)
	if err != nil || len(apps) != 1 || apps[0].Name != "jobvm-1" {
		t.Fatalf("old format: %+v %v", apps, err)
	}
	list := `[{"app_id":1,"private_key":"k"},{"name":"extra","app_id":2,"private_key":"k2"}]`
	apps, err = ParseAppConfigs(list)
	if err != nil || len(apps) != 2 || apps[1].Name != "extra" || apps[0].Name != "jobvm-1" {
		t.Fatalf("list: %+v %v", apps, err)
	}
	b, _ := EncodeAppConfigs(apps)
	again, err := ParseAppConfigs(string(b))
	if err != nil || len(again) != 2 || again[1].AppID != 2 {
		t.Errorf("round trip: %+v %v", again, err)
	}
	for _, empty := range []string{"", "{}", "[]"} {
		if a, err := ParseAppConfigs(empty); a != nil || err != nil {
			t.Errorf("%q: %v %v", empty, a, err)
		}
	}
	if _, err := ParseAppConfigs(`[{"app_id":1,"private_key":"k","name":"a"},{"app_id":2,"private_key":"k","name":"a"}]`); err == nil {
		t.Error("duplicate names must fail")
	}
	if c, ok, err := ParseAppConfig(list); !ok || err != nil || c.AppID != 1 {
		t.Errorf("ParseAppConfig of a list: %+v %v %v", c, ok, err)
	}
	if nextName([]AppConfig{{Name: "jobvm-1"}, {Name: "jobvm-3"}}) != "jobvm-2" {
		t.Error("nextName")
	}
}

func TestAddSecondApp(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{
			"id": 43, "slug": "jobvm-p-jobvm-2", "pem": "pem2", "webhook_secret": "whs2",
			"owner": map[string]any{"login": "acme", "type": "Organization"},
		})
	}))
	defer gh.Close()
	store := &memAppsStore{apps: []AppConfig{{Name: "jobvm-1", AppID: 42, Slug: "jobvm-p", PrivateKey: "pem1", Owner: "acme"}}}
	var changed []AppConfig
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: gh.URL, WebURL: "https://github.example", Store: store,
		Configured: func() bool { return true },
		OnChange:   func(a []AppConfig) { changed = a },
		Log:        quiet(),
		Page:       PageOn, // the operator opened the page again to add an App
		OwnerType:  func(context.Context, string) (string, error) { return "Organization", nil },
	}
	c := newClient(t, h)
	c.login("tok")
	body := c.get("/setup").Body.String()
	if !strings.Contains(body, "configured already") || !strings.Contains(body, "/setup?add=1&amp;owner=acme") ||
		!strings.Contains(body, "jobvm-1") || strings.Contains(body, "tok") {
		t.Fatalf("no add link (or the token in the page): %s", body)
	}
	body = c.get("/setup?add=1&owner=acme").Body.String()
	action, manifest := formOf(t, body)
	state := action.Query().Get("state")
	if manifest["name"] != "JobVM p jobvm-2" || manifest["hook_attributes"].(map[string]any)["active"] != false ||
		perms(manifest)["checks"] != "write" {
		t.Errorf("manifest %v", manifest)
	}
	if action.Path != "/organizations/acme/settings/apps/new" || !strings.Contains(body, "Create GitHub App") {
		t.Errorf("form %s", body)
	}
	rec := c.get("/setup/callback?code=c2&state=" + url.QueryEscape(state))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "https://github.example/apps/jobvm-p-jobvm-2/installations/new") {
		t.Fatalf("callback %d %s", rec.Code, rec.Body)
	}
	if b := rec.Body.String(); !strings.Contains(b, "Only select repositories") || !strings.Contains(b, "the same repositories as the first App") {
		t.Errorf("the install step of App 2: %s", b)
	}
	if len(store.apps) != 2 || store.apps[1].Name != "jobvm-2" || store.apps[1].AppID != 43 || len(changed) != 2 {
		t.Errorf("apps %+v changed %d", store.apps, len(changed))
	}
	// The same App again (a second callback) does not add a copy. The
	// state is for one time only.
	if rec := c.get("/setup/callback?code=c2&state=" + url.QueryEscape(state)); rec.Code != 403 {
		t.Errorf("a second callback with the same state: %d", rec.Code)
	}
	if len(store.apps) != 2 {
		t.Errorf("duplicate App: %+v", store.apps)
	}
}

// slowAppsStore is a Secret Manager that is down: LoadApps waits until
// the context ends, as the client that retries Unavailable.
type slowAppsStore struct{ memStore }

func (s *slowAppsStore) LoadApps(ctx context.Context) ([]AppConfig, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *slowAppsStore) SaveApps(context.Context, []AppConfig) error { return nil }

// Bug 27 (stress test part 3): the setup page waited 60 s when Secret
// Manager was down. Now the read has a limit (LoadTimeout), and the page
// answers 503 with "try again".
func TestSetupPageSecretsDown(t *testing.T) {
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", Store: &slowAppsStore{},
		Configured: func() bool { return true }, LoadTimeout: 50 * time.Millisecond, Page: PageOn,
		Log: quiet(),
	}
	c := newClient(t, h)
	c.login("tok")
	start := time.Now()
	rec := c.get("/setup")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the page took %v", d)
	}
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Try again in some minutes") {
		t.Errorf("code %d body %s", rec.Code, rec.Body.String())
	}
	if DefaultLoadTimeout >= 60*time.Second {
		t.Errorf("DefaultLoadTimeout %v; want below the 60 s of the client", DefaultLoadTimeout)
	}
}

// runner_scope "auto": the manifest follows the account type of the
// owner. An organization gets organization runners and no
// "administration: write"; a personal account gets repository runners.
func TestPermissionsAuto(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    PermOptions
		want string
	}{
		{"auto, owner not known: both", ScopeOptions("auto", nil),
			"map[actions:write administration:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"auto, organization", ScopeOptions("auto", nil).ForAccount("Organization"),
			"map[actions:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"auto, user", ScopeOptions("auto", nil).ForAccount("User"),
			"map[actions:write administration:write checks:write contents:read metadata:read]"},
		{"auto, user with an organization scale set", ScopeOptions("auto", []bool{false}).ForAccount("User"),
			"map[actions:write administration:write checks:write contents:read metadata:read organization_self_hosted_runners:write]"},
		{"fixed repo, organization", ScopeOptions("repo", nil).ForAccount("Organization"),
			"map[actions:write administration:write checks:write contents:read metadata:read]"},
	} {
		if got := fmt.Sprint(tc.o.ManifestPermissions()); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}

	types := map[string]string{"acme": "Organization", "bob": "User"}
	newH := func() *Handler {
		return &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", Store: &memStore{}, Log: quiet(),
			Owners: []string{"acme", "bob"}, Perms: ScopeOptions("auto", nil),
			OwnerType: func(_ context.Context, o string) (string, error) { return types[o], nil }}
	}
	// The setup page: a mixed install (one organization, one user).
	c := newClient(t, newH())
	c.login("tok")
	action, m := formOf(t, c.get("/setup?owner=acme").Body.String())
	if p := perms(m); p["administration"] != nil || p["organization_self_hosted_runners"] != "write" || !strings.Contains(action.Path, "/organizations/acme/") {
		t.Errorf("acme: %s %v", action, p)
	}
	action, m = formOf(t, c.get("/setup?owner=bob").Body.String())
	if p := perms(m); p["administration"] != "write" || p["organization_self_hosted_runners"] != nil || action.Path != "/settings/apps/new" {
		t.Errorf("bob: %s %v", action, p)
	}
	_, m = formOf(t, c.get("/setup?personal=1").Body.String())
	if p := perms(m); p["administration"] != "write" || p["organization_self_hosted_runners"] != nil {
		t.Errorf("personal link: %v", p)
	}

	// The console form (StartForm) does the same.
	h := newH()
	ctx := context.Background()
	for owner, want := range map[string][2]string{
		"acme": {"/organizations/acme/settings/apps/new", "org"},
		"bob":  {"/settings/apps/new", "repo"},
		"":     {"/settings/apps/new", "repo"},
	} {
		a, mj, _, err := h.StartForm(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(a)
		var mf map[string]any
		if err := json.Unmarshal([]byte(mj), &mf); err != nil {
			t.Fatal(err)
		}
		p := perms(mf)
		gotScope := "repo"
		if p["organization_self_hosted_runners"] == "write" && p["administration"] == nil {
			gotScope = "org"
		}
		if u.Path != want[0] || gotScope != want[1] {
			t.Errorf("StartForm(%q): %s %v", owner, u.Path, p)
		}
	}
}

// F-08 (the security review of 2026-11-27): with
// setup_page = "off", an existing App and no session cookie, the callback
// does not save an App. Before the fix it answered HTTP 200.
func TestCallbackPageOff(t *testing.T) {
	gh := ghConversion("acme", "Organization")
	defer gh.Close()
	store := &memStore{}
	h := &Handler{Token: "tok", Page: PageOff, ServiceURL: "https://ctl.example", AppName: "JobVM p", APIURL: gh.URL,
		WebURL: "https://github.example", Store: store, Log: quiet(), Configured: func() bool { return true }}
	c := newClient(t, h)
	for _, st := range []string{"x", "1.2.3"} {
		if rec := c.get("/setup/callback?code=abc123&state=" + st); rec.Code == 200 || len(store.saved) != 0 {
			t.Errorf("state %q: %d, saved %d", st, rec.Code, len(store.saved))
		}
	}
	// Auto mode after the first App: the same.
	h.Page = PageAuto
	if rec := c.get("/setup/callback?code=abc123&state=x"); rec.Code == 200 || len(store.saved) != 0 {
		t.Errorf("auto with an App: %d, saved %d", rec.Code, len(store.saved))
	}
}

// F-08: the state is random for each form, bound to the session of the
// browser, and good for one callback. A state from the request log,
// without the cookies of that browser, does not save an App.
func TestCallbackState(t *testing.T) {
	gh := ghConversion("acme", "Organization")
	defer gh.Close()
	store := &memStore{}
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", APIURL: gh.URL,
		WebURL: "https://github.example", Store: store, Log: quiet(), Owners: []string{"acme"},
		Configured: func() bool { return len(store.saved) > 0 },
		OwnerType:  func(context.Context, string) (string, error) { return "Organization", nil }}
	a := newClient(t, h)
	a.login("tok")
	s1 := a.formState("/setup")
	s2 := a.formState("/setup")
	if s1 == s2 || s1 == "" {
		t.Fatalf("the state is not new for each form: %q %q", s1, s2)
	}
	if strings.Contains(s2, h.mac("jobvm-setup-state")) {
		t.Error("the state has the old static value")
	}
	// The other client has its own session: the state of a does not work.
	b := newClient(t, h)
	b.login("tok")
	b.formState("/setup")
	if rec := b.get("/setup/callback?code=abc123&state=" + url.QueryEscape(s2)); rec.Code != 403 {
		t.Errorf("a state of another session: %d", rec.Code)
	}
	// No session cookie (only the state cookie): refused.
	nc := newClient(t, h)
	nc.jar = a.jar
	if rec := nc.get("/setup/callback?code=abc123&state=" + url.QueryEscape(s2)); rec.Code != 403 {
		t.Errorf("no session: %d", rec.Code)
	}
	// The state of an older form of the same browser: refused.
	if rec := a.get("/setup/callback?code=abc123&state=" + url.QueryEscape(s1)); rec.Code != 403 {
		t.Errorf("an older state: %d", rec.Code)
	}
	if len(store.saved) != 0 {
		t.Fatalf("saved %+v", store.saved)
	}
	s3 := a.formState("/setup")
	if rec := a.get("/setup/callback?code=abc123&state=" + url.QueryEscape(s3)); rec.Code != 200 || len(store.saved) != 1 {
		t.Fatalf("the good state: %d %s", rec.Code, rec.Body)
	}
}

// F-08: the console flow (StartForm) gives the cookies of a setup
// session. With them the callback saves the App. StartForm checks the
// page mode and the expiry.
func TestStartFormCallback(t *testing.T) {
	gh := ghConversion("acme", "Organization")
	defer gh.Close()
	store := &memStore{}
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", APIURL: gh.URL,
		WebURL: "https://github.example", Store: store, Log: quiet(), Owners: []string{"acme"},
		Configured: func() bool { return len(store.saved) > 0 },
		OwnerType:  func(context.Context, string) (string, error) { return "Organization", nil }}
	action, _, cookies, err := h.StartForm(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(action)
	state := u.Query().Get("state")
	var names []string
	for _, ck := range cookies {
		names = append(names, ck.Name)
		if !ck.HttpOnly || !ck.Secure || ck.Path != "/setup" || ck.SameSite != http.SameSiteLaxMode {
			t.Errorf("cookie %+v", ck)
		}
	}
	c := newClient(t, h)
	if rec := c.get("/setup/callback?code=abc123&state=" + url.QueryEscape(state)); rec.Code != 403 {
		t.Errorf("without the cookies of StartForm: %d", rec.Code)
	}
	c.keep(cookies)
	if c.cookie == nil {
		t.Fatalf("StartForm gave no session cookie: %v", names)
	}
	if rec := c.get("/setup/callback?code=abc123&state=" + url.QueryEscape(state)); rec.Code != 200 || len(store.saved) != 1 {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	// The page is off after the first App: StartForm refuses.
	if _, _, _, err := h.StartForm(context.Background(), "acme"); err == nil {
		t.Error("StartForm after the first App")
	}
	h2 := &Handler{Token: "tok", Page: PageOff, Store: &memStore{}, Log: quiet()}
	if _, _, _, err := h2.StartForm(context.Background(), "acme"); err == nil {
		t.Error("StartForm with setup_page off")
	}
	h3 := &Handler{Token: "tok", Store: &memStore{}, Log: quiet(), Expires: time.Now().Add(-time.Minute)}
	if _, _, _, err := h3.StartForm(context.Background(), "acme"); err == nil {
		t.Error("StartForm after the expiry")
	}
}

// F-21 (the security review of 2026-11-27): the console form
// checks allowed_owners, as the setup page does.
func TestStartFormAllowedOwners(t *testing.T) {
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", Store: &memStore{}, Log: quiet(),
		Owners: []string{"acme"}, OwnerType: func(context.Context, string) (string, error) { return "Organization", nil }}
	if _, _, _, err := h.StartForm(context.Background(), "other"); err == nil || !strings.Contains(err.Error(), "allowed_owners") {
		t.Errorf("an owner that is not allowed: %v", err)
	}
	if _, _, _, err := h.StartForm(context.Background(), "ACME"); err != nil {
		t.Errorf("an allowed owner: %v", err)
	}
}

// The setup pages have a Content-Security-Policy. Its hashes match the
// inline script and the inline style that the browser gets.
func TestSetupCSP(t *testing.T) {
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", WebURL: "https://github.example/", Log: quiet(),
		Store: &memStore{}, Expires: time.Now().Add(TokenLifetime)}
	rec := newClient(t, h).get("/setup")
	csp := rec.Header().Get("Content-Security-Policy")
	body := rec.Body.String()
	hash := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	script := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindStringSubmatch(body)
	css := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindStringSubmatch(body)
	if script == nil || css == nil {
		t.Fatalf("the unlock page has no script or no style: %s", body)
	}
	for _, want := range []string{
		"default-src 'none';",
		"script-src " + hash(script[1]) + ";",
		"style-src " + hash(css[1]) + ";",
		"form-action 'self' https://github.example;",
		"base-uri 'none';",
		"frame-ancestors 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q: no %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP %q allows all inline code", csp)
	}
	// The other page has the same header.
	h.Page = PageOff
	if rec := newClient(t, h).get("/setup"); rec.Code != http.StatusNotFound || rec.Header().Get("Content-Security-Policy") != csp {
		t.Errorf("the off page: %d, CSP %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
}

// The listing fields of the manifest: the homepage, the description
// (what the App does, what it reads, where the runners run) and a
// private App (a study).
func TestManifestListing(t *testing.T) {
	h := &Handler{ServiceURL: "https://ctl.example", AppName: "JobVM p"}
	m := h.manifestFor(1, PermOptions{RepoRunners: true})
	if m["url"] != "https://jobvm.dev" || m["public"] != false || m["name"] != "JobVM p" {
		t.Errorf("manifest %v", m)
	}
	want := "Runs each GitHub Actions job on a new short-lived VM in your own Google Cloud project. " +
		"It reads job, workflow and repository data, and the JobVM config and workflow files. " +
		"Docs: https://jobvm.dev/docs/github-apps"
	if d := m["description"]; d != want {
		t.Errorf("description %q, want %q", d, want)
	}
	// Without "contents: read", the text must not say that it reads files.
	d := h.manifestFor(1, PermOptions{RepoRunners: true, NoRepoFiles: true})["description"].(string)
	if !strings.Contains(d, "does not read repository files") || strings.Contains(d, "workflow files") {
		t.Errorf("no-files description %q", d)
	}
	h.Where = WhereHomelab
	if d := h.manifestFor(1, PermOptions{})["description"].(string); !strings.Contains(d, "VM on your own Incus host.") || strings.Contains(d, "Google") {
		t.Errorf("homelab description %q", d)
	}
	if d := h.manifestFor(2, PermOptions{})["description"].(string); d != "More GitHub API rate limit for JobVM (App 2). It gets no webhooks." {
		t.Errorf("App 2 description %q", d)
	}
}

// TestPagesForPhones checks that each setup page is ready for a phone
// and keeps its CSP: the viewport and color-scheme meta, one inline
// style element whose hash is in the CSP, and nothing from another
// origin.
func TestPagesForPhones(t *testing.T) {
	gh := ghConversion("acme", "Organization")
	defer gh.Close()
	h := &Handler{
		Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p",
		APIURL: gh.URL, WebURL: "https://github.example", Store: &memStore{},
		Log: quiet(), Owners: []string{"acme", "beta"}, Page: PageOn,
		OwnerType: func(context.Context, string) (string, error) { return "Organization", nil },
	}
	c := newClient(t, h)
	pages := map[string]*httptest.ResponseRecorder{"unlock": c.get("/setup")}
	c.login("tok")
	pages["choice"] = c.get("/setup")
	pages["form"] = c.get("/setup?owner=acme")
	state := url.QueryEscape(c.formState("/setup?owner=acme"))
	pages["installed"] = c.get("/setup/callback?code=abc123&state=" + state)
	pages["error"] = c.get("/setup/callback?code=abc123&state=wrong")

	re := regexp.MustCompile(`(?s)<style>(.*?)</style>`)
	for name, rec := range pages {
		body := rec.Body.String()
		for _, want := range []string{`<meta name="viewport" content="width=device-width,initial-scale=1">`,
			`<meta name="color-scheme" content="light dark">`, "prefers-color-scheme:dark", "overflow-wrap:anywhere"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %q", name, want)
			}
		}
		m := re.FindAllStringSubmatch(body, -1)
		if len(m) != 1 {
			t.Fatalf("%s: %d style elements, want 1", name, len(m))
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "style-src "+cspHash(m[0][1])+";") {
			t.Errorf("%s: the CSP %q does not allow the style element", name, csp)
		}
		if strings.Contains(body, "@import") || strings.Contains(body, "url(") || strings.Contains(body, `style="`) {
			t.Errorf("%s: the page loads a style from a file or has a style attribute", name)
		}
		if strings.Contains(body, "whs") || strings.Contains(body, "PRIVATE KEY") {
			t.Errorf("%s: the page shows a secret value", name)
		}
	}
	if !strings.Contains(pages["choice"].Body.String(), `<ul class="choices">`) {
		t.Errorf("choice page: %s", pages["choice"].Body)
	}
	if !strings.Contains(pages["form"].Body.String(), `<table class="perms" aria-label="Permissions">`) {
		t.Errorf("form page: %s", pages["form"].Body)
	}
}

func TestManifestPushEvent(t *testing.T) {
	h := &Handler{ServiceURL: "https://ctl.example", AppName: "JobVM p"}
	if got := fmt.Sprint(h.manifestFor(1, PermOptions{})["default_events"]); got != "[workflow_job workflow_run]" {
		t.Errorf("default PushEvent=false: %s", got)
	}
	h.PushEvent = true
	if got := fmt.Sprint(h.manifestFor(1, PermOptions{})["default_events"]); got != "[workflow_job workflow_run push]" {
		t.Errorf("PushEvent=true with contents: %s", got)
	}
	if got := fmt.Sprint(h.manifestFor(1, PermOptions{NoRepoFiles: true})["default_events"]); got != "[workflow_job workflow_run]" {
		t.Errorf("PushEvent=true without contents: %s", got)
	}
}

func TestManifestCallbackURL(t *testing.T) {
	h := &Handler{
		Token:       "tok",
		ServiceURL:  "https://jobvm-controller-1.us-central1.run.app/",
		CallbackURL: "https://jobvm-console-1.us-central1.run.app/",
		AppName:     "JobVM test",
	}
	m := h.Manifest()
	if got := m["redirect_url"]; got != "https://jobvm-console-1.us-central1.run.app/setup/callback" {
		t.Errorf("redirect_url %v", got)
	}
	hook, _ := m["hook_attributes"].(map[string]any)
	if got := hook["url"]; got != "https://jobvm-controller-1.us-central1.run.app/webhook" {
		t.Errorf("webhook url %v", got)
	}
}

// The setup flow adds more Apps than two, each with its own name.
func TestAddMoreApps(t *testing.T) {
	id := 42
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id++
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"id": id, "slug": "jobvm-p-" + strconv.Itoa(id), "pem": "pem", "webhook_secret": "whs", "owner": map[string]any{"login": "acme", "type": "Organization"}})
	}))
	defer gh.Close()
	store := &memAppsStore{apps: []AppConfig{{Name: "jobvm-1", AppID: 42, Slug: "jobvm-p", PrivateKey: "pem1", Owner: "acme"}}}
	h := &Handler{Token: "tok", ServiceURL: "https://ctl.example", AppName: "JobVM p", APIURL: gh.URL, WebURL: "https://github.example", Store: store,
		Configured: func() bool { return true }, Log: quiet(), Page: PageOn,
		OwnerType: func(context.Context, string) (string, error) { return "Organization", nil }}
	c := newClient(t, h)
	c.login("tok")
	for n := 2; n <= 4; n++ {
		state := c.formState("/setup?add=1&owner=acme")
		if rec := c.get("/setup/callback?code=c&state=" + url.QueryEscape(state)); rec.Code != 200 {
			t.Fatalf("App %d: %d %s", n, rec.Code, rec.Body)
		}
		if len(store.apps) != n || store.apps[n-1].Name != "jobvm-"+strconv.Itoa(n) || store.apps[0].AppID != 42 {
			t.Fatalf("after App %d: %+v", n, store.apps)
		}
	}
}
