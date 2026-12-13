package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TysonLabs/blockyard/internal/archive"
	"github.com/TysonLabs/blockyard/internal/auth"
	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/servers"
	"github.com/TysonLabs/blockyard/internal/store"
)

const (
	parentPW = "parent-password-1"
	kidPW    = "kiddo-password-1"
)

var cheapHash = auth.Params{Time: 1, MemoryKiB: 8 * 1024, Threads: 1}

type env struct {
	t       *testing.T
	store   *store.Store
	srv     *Server
	ts      *httptest.Server
	rt      *runtime.Fake
	mgr     *servers.Manager
	cat     *fakeCatalogue
	games   *fakeGames
	loaders *fakeLoaders
	review  *fakeReviewer
	// addonDir is where the library's files go.
	addonDir string
}

// newEnv starts a server on an empty database (setup not done).
func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return startEnv(t, st)
}

func startEnv(t *testing.T, st *store.Store) *env {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt := runtime.NewFake()
	mgr, err := servers.New(context.Background(), st, rt, log)
	if err != nil {
		t.Fatal(err)
	}
	arc := archive.New(st, rt, mgr.ContainerName, log)
	mgr.SetBeforeRemove(arc.Drain)
	cat := &fakeCatalogue{}
	addonDir := t.TempDir()
	mgr.SetAddonDir(addonDir)
	games := newFakeGames(t)
	loaders := &fakeLoaders{}
	reviewer := &fakeReviewer{}
	srv, err := New(context.Background(), Config{HashParams: cheapHash, Version: "test", Catalogue: cat, Games: games, Loaders: loaders, Review: reviewer, AddonDir: addonDir, PackDir: filepath.Join(filepath.Dir(addonDir), "packs")}, st, mgr, arc, log)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	// Close order matters: the HTTP server first, then the workers, then
	// (registered earlier, so run later) the database.
	t.Cleanup(mgr.Close)
	t.Cleanup(ts.Close)
	// The archiver runs as in the real program; it stops before the
	// workers and the database go.
	arcCtx, arcStop := context.WithCancel(context.Background())
	arcDone := make(chan struct{})
	go func() { arc.Run(arcCtx); close(arcDone) }()
	t.Cleanup(func() { arcStop(); <-arcDone })
	return &env{t: t, store: st, srv: srv, ts: ts, rt: rt, mgr: mgr, cat: cat, games: games, loaders: loaders, review: reviewer, addonDir: addonDir}
}

// newEnvWithFamily starts a server that already has a parent ("dana") and a
// server manager ("kiddo").
func newEnvWithFamily(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	addUser(t, st, "dana", "Dana", store.RoleParent, parentPW)
	addUser(t, st, "kiddo", "Kiddo", store.RoleManager, kidPW)
	return startEnv(t, st)
}

func addUser(t *testing.T, st *store.Store, username, name string, role store.Role, pw string) *store.User {
	t.Helper()
	h, err := cheapHash.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(context.Background(), store.Actor{Name: "test"}, store.NewUser{
		Username: username, DisplayName: name, Role: role, PasswordHash: h,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// browser is an HTTP client with its own cookie jar that does not follow
// redirects, so a test sees each response as it is.
type browser struct {
	t  *testing.T
	e  *env
	c  *http.Client
	ua string
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: e.t, e: e, c: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type response struct {
	status   int
	body     string
	location string
	header   http.Header
}

func (b *browser) do(req *http.Request) response {
	b.t.Helper()
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, body: string(body), location: resp.Header.Get("Location"), header: resp.Header}
}

func (b *browser) get(path string) response {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.e.ts.URL+path, nil)
	return b.do(req)
}

func (b *browser) post(path string, form url.Values) response {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.e.ts.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.do(req)
}

var csrfRE = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// csrf reads the CSRF token from a signed-in page.
func (b *browser) csrf() string {
	b.t.Helper()
	r := b.get("/account")
	m := csrfRE.FindStringSubmatch(r.body)
	if m == nil {
		b.t.Fatalf("no CSRF token on /account (status %d)", r.status)
	}
	return m[1]
}

// postForm posts a signed-in form with the session's CSRF token.
func (b *browser) postForm(path string, form url.Values) response {
	b.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", b.csrf())
	return b.post(path, form)
}

func (b *browser) login(username, pw string) response {
	b.t.Helper()
	return b.post("/login", url.Values{"username": {username}, "password": {pw}})
}

func (e *env) signedIn(username, pw string) *browser {
	e.t.Helper()
	b := e.browser()
	if r := b.login(username, pw); r.status != http.StatusSeeOther || r.location != "/" {
		e.t.Fatalf("sign-in as %s: status %d, location %q", username, r.status, r.location)
	}
	return b
}

func (e *env) audit() string {
	e.t.Helper()
	rows, _, err := e.store.ListAudit(context.Background(), 0, store.AuditPageMax)
	if err != nil {
		e.t.Fatal(err)
	}
	var sb strings.Builder
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		sb.WriteString(r.ActorName + " " + r.Action + " " + r.Target + " " + r.Detail + "\n")
	}
	return sb.String()
}

// concretePath turns a route pattern into a request: wildcards become "1".
func concretePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.ReplaceAll(path, "{$}", "")
	path = regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "1")
	return method, path
}

// TestRoutes_AccessMatrix walks the whole route table. A route added without
// the right guard fails here.
func TestRoutes_AccessMatrix(t *testing.T) {
	e := newEnvWithFamily(t)
	anon := e.browser()
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	kidCSRF, parentCSRF := kid.csrf(), parent.csrf()

	public := map[string]bool{
		"GET /healthz": true, "GET /static/": true,
		"GET /setup": true, "POST /setup": true, "GET /login": true, "POST /login": true,
	}
	sawUser, sawParent := 0, 0
	for _, rt := range e.srv.routes() {
		method, path := concretePath(rt.pattern)
		if (rt.access == accessPublic) != public[rt.pattern] {
			t.Errorf("%s: access level %d disagrees with the public list in this test; a route that needs no session must be listed here on purpose", rt.pattern, rt.access)
		}
		if rt.access == accessPublic {
			continue
		}
		send := func(b *browser, csrf string) response {
			if method == http.MethodGet {
				return b.get(path)
			}
			form := url.Values{}
			if csrf != "" {
				form.Set("csrf_token", csrf)
			}
			return b.post(path, form)
		}

		// Nobody signed in: a page redirects to sign-in, a form is refused.
		r := send(anon, "")
		if method == http.MethodGet {
			if r.status != http.StatusSeeOther || r.location != "/login" {
				t.Errorf("%s anonymous: status %d location %q, want 303 to /login", rt.pattern, r.status, r.location)
			}
		} else if r.status != http.StatusUnauthorized {
			t.Errorf("%s anonymous: status %d, want 401", rt.pattern, r.status)
		}

		// Signed in, form without and with a wrong CSRF token: refused.
		if method != http.MethodGet {
			for _, b := range []*browser{kid, parent} {
				if r := send(b, ""); r.status != http.StatusForbidden {
					t.Errorf("%s without CSRF token: status %d, want 403", rt.pattern, r.status)
				}
			}
			// The kid's token is not valid in the parent's session.
			if r := send(parent, kidCSRF); r.status != http.StatusForbidden {
				t.Errorf("%s with another session's CSRF token: status %d, want 403", rt.pattern, r.status)
			}
		}

		// The policy is stated here, apart from the route table: every
		// /people, /audit, /settings and /trash route is for a parent only. A route registered
		// at a lower level fails here instead of skipping the checks below.
		if f := strings.Fields(rt.pattern); len(f) == 2 {
			parentArea := false
			for _, area := range []string{"/people", "/audit", "/settings", "/trash", "/chat", "/library"} {
				parentArea = parentArea || strings.HasPrefix(f[1], area)
			}
			if parentArea != (rt.access == accessParent) {
				t.Errorf("%s: parent-only area is %v but the route is registered as parent-only %v", rt.pattern, parentArea, rt.access == accessParent)
			}
		} else {
			t.Errorf("%s: pattern is not \"METHOD /path\"", rt.pattern)
		}

		switch rt.access {
		case accessUser:
			sawUser++
		case accessParent:
			sawParent++
			// A server manager with a valid token is still refused.
			if r := send(kid, kidCSRF); r.status != http.StatusForbidden {
				t.Errorf("%s as server manager: status %d, want 403", rt.pattern, r.status)
			}
			// And the parent is not (any status but 401/403 proves the guard passed).
			if rt.pattern != "POST /people/{id}/disable" { // would refuse "self" anyway; covered elsewhere
				if r := send(parent, parentCSRF); r.status == http.StatusForbidden || r.status == http.StatusUnauthorized {
					t.Errorf("%s as parent: status %d, want the guard to pass", rt.pattern, r.status)
				}
			}
		}
	}
	if sawUser == 0 || sawParent == 0 {
		t.Fatalf("the matrix walked %d user and %d parent routes: it is not testing anything", sawUser, sawParent)
	}
	// The matrix above must not have changed anything as the kid.
	if strings.Contains(e.audit(), "kiddo user.") {
		t.Errorf("a server manager changed an account:\n%s", e.audit())
	}
}

func TestSetup_Flow(t *testing.T) {
	e := newEnv(t)
	code := e.srv.SetupCode()
	if len(code) < 20 {
		t.Fatalf("setup code %q is too short", code)
	}
	b := e.browser()

	// Before setup: sign-in sends you to setup.
	if r := b.get("/login"); r.status != http.StatusSeeOther || r.location != "/setup" {
		t.Fatalf("GET /login before setup: %d %q", r.status, r.location)
	}
	if r := b.get("/setup"); r.status != http.StatusOK || !strings.Contains(r.body, "Setup code") {
		t.Fatalf("GET /setup: %d", r.status)
	}
	form := url.Values{
		"setup_code": {"WRONGCODEWRONGCODEWRONG0"}, "username": {"Dana"}, "display_name": {"Dana"},
		"password": {parentPW}, "password_confirm": {parentPW},
	}
	if r := b.post("/setup", form); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "setup code is not correct") {
		t.Fatalf("wrong setup code: %d", r.status)
	}
	if n, _ := e.store.CountUsers(context.Background()); n != 0 {
		t.Fatalf("a wrong setup code created an account")
	}

	form.Set("setup_code", code)
	form.Set("password_confirm", parentPW+"x")
	if r := b.post("/setup", form); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "do not match") {
		t.Fatalf("mismatched passwords: %d", r.status)
	}
	form.Set("password", "short")
	form.Set("password_confirm", "short")
	if r := b.post("/setup", form); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "10 to 128 characters") {
		t.Fatalf("short password: %d %s", r.status, r.body)
	}

	form.Set("password", parentPW)
	form.Set("password_confirm", parentPW)
	r := b.post("/setup", form)
	if r.status != http.StatusSeeOther || r.location != "/" {
		t.Fatalf("setup: %d %q %s", r.status, r.location, r.body)
	}
	// Setup signs the new parent in.
	if r := b.get("/"); r.status != http.StatusOK || !strings.Contains(r.body, "No Minecraft servers yet") || !strings.Contains(r.body, "Dana") {
		t.Fatalf("home after setup: %d", r.status)
	}
	u, err := e.store.UserByUsername(context.Background(), "dana")
	if err != nil || u.Role != store.RoleParent {
		t.Fatalf("first account: %+v %v", u, err)
	}

	// Setup is closed: the code is gone, the page redirects, a replay with
	// the old code creates nothing.
	if e.srv.SetupCode() != "" {
		t.Fatal("setup code still set after setup")
	}
	other := e.browser()
	if r := other.get("/setup"); r.status != http.StatusSeeOther || r.location != "/login" {
		t.Fatalf("GET /setup after setup: %d %q", r.status, r.location)
	}
	form.Set("username", "mallory")
	if r := other.post("/setup", form); r.status != http.StatusSeeOther || r.location != "/login" {
		t.Fatalf("POST /setup after setup: %d %q", r.status, r.location)
	}
	if n, _ := e.store.CountUsers(context.Background()); n != 1 {
		t.Fatalf("a replayed setup created an account: %d users", n)
	}
}

func TestSetup_CodeGuessesAreThrottled(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	form := url.Values{"setup_code": {"GUESS"}, "username": {"mallory"}, "display_name": {"M"}, "password": {parentPW}, "password_confirm": {parentPW}}
	last := 0
	for range 8 {
		last = b.post("/setup", form).status
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("eighth wrong setup code: status %d, want 429", last)
	}
	// While locked, even the right code is refused from that address.
	form.Set("setup_code", e.srv.SetupCode())
	if r := b.post("/setup", form); r.status != http.StatusTooManyRequests {
		t.Fatalf("right code while locked: status %d, want 429", r.status)
	}
}

func TestLogin_FailuresLookAlikeAndAreAudited(t *testing.T) {
	e := newEnvWithFamily(t)
	gone := addUser(t, e.store, "gone", "Gone", store.RoleManager, kidPW)
	if err := e.store.SetDisabled(context.Background(), store.Actor{Name: "test"}, gone.ID, true); err != nil {
		t.Fatal(err)
	}
	b := e.browser()

	cases := []struct{ name, user, pw string }{
		{"wrong password", "kiddo", "not-the-password"},
		{"unknown account", "nobody", kidPW},
		{"disabled account, right password", "gone", kidPW},
		{"username that fails the grammar", "hunter2 is my password", kidPW},
	}
	var bodies []string
	for _, c := range cases {
		r := b.login(c.user, c.pw)
		if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, msgBadLogin) {
			t.Errorf("%s: status %d, want 422 with the generic message", c.name, r.status)
		}
		if strings.Contains(r.header.Get("Set-Cookie"), sessionCookie+"=") && !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
			t.Errorf("%s: a session cookie was set", c.name)
		}
		// Same page apart from the echoed username.
		bodies = append(bodies, strings.ReplaceAll(r.body, `value="`+c.user+`"`, `value=""`))
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("the page for %q differs from the page for %q", cases[i].name, cases[0].name)
		}
	}

	log := e.audit()
	for _, want := range []string{
		"anonymous session.login_failed kiddo addr=127.0.0.1",
		"anonymous session.login_failed gone addr=127.0.0.1",
		"anonymous session.login_failed (unknown account) addr=127.0.0.1",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("audit log lacks %q:\n%s", want, log)
		}
	}
	// Text typed into the username box is never stored.
	if strings.Contains(log, "hunter2") || strings.Contains(log, "nobody") {
		t.Errorf("typed username text reached the audit log:\n%s", log)
	}

	// A right password still works, and is audited.
	if r := b.login("  KIDDO ", kidPW); r.status != http.StatusSeeOther {
		t.Fatalf("sign-in with the right password: %d", r.status)
	}
	if !strings.Contains(e.audit(), "kiddo session.login kiddo") {
		t.Errorf("sign-in not audited:\n%s", e.audit())
	}
}

func TestLogin_ThrottleLocksAndAudits(t *testing.T) {
	e := newEnvWithFamily(t)
	b := e.browser()
	for i := range 5 {
		if r := b.login("dana", "wrong-password-"+string(rune('a'+i))); r.status != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d: status %d", i+1, r.status)
		}
	}
	// Locked: the right password is refused too, without being checked.
	r := b.login("dana", parentPW)
	if r.status != http.StatusTooManyRequests || !strings.Contains(r.body, "Too many failed attempts") {
		t.Fatalf("sixth attempt: status %d, want 429", r.status)
	}
	if r := b.get("/"); r.status != http.StatusSeeOther {
		t.Fatalf("a locked-out sign-in produced a session")
	}
	log := e.audit()
	if strings.Count(log, "session.login_failed dana") != 4 || strings.Count(log, "session.login_locked dana") != 1 {
		t.Errorf("want 4 login_failed and 1 login_locked for dana:\n%s", log)
	}
	// Another account from the same address is not locked.
	if r := b.login("kiddo", kidPW); r.status != http.StatusSeeOther {
		t.Fatalf("another account was locked out: %d", r.status)
	}
}

func TestSession_CookieAndLogout(t *testing.T) {
	e := newEnvWithFamily(t)
	b := e.browser()
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/login", strings.NewReader(url.Values{"username": {"kiddo"}, "password": {kidPW}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var sc *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			sc = c
		}
	}
	if sc == nil {
		t.Fatal("no session cookie")
	}
	if !sc.HttpOnly || sc.SameSite != http.SameSiteLaxMode || sc.Path != "/" || sc.MaxAge <= 0 {
		t.Errorf("session cookie attributes: %+v", sc)
	}
	if len(sc.Value) < 40 {
		t.Errorf("session token too short: %d", len(sc.Value))
	}

	// Signed in: /login sends you home.
	if r := b.get("/login"); r.status != http.StatusSeeOther || r.location != "/" {
		t.Errorf("GET /login while signed in: %d %q", r.status, r.location)
	}
	if r := b.postForm("/logout", nil); r.status != http.StatusSeeOther || r.location != "/login" {
		t.Fatalf("logout: %d %q", r.status, r.location)
	}
	if r := b.get("/"); r.status != http.StatusSeeOther || r.location != "/login" {
		t.Fatalf("home after logout: %d %q", r.status, r.location)
	}
	// The old cookie value is dead on the server, not just cleared in the browser.
	if _, _, err := e.store.SessionUser(context.Background(), sc.Value); err == nil {
		t.Fatal("the session row survived logout")
	}
	if r := b.get("/login"); !strings.Contains(r.body, "You are signed out.") {
		t.Errorf("no signed-out flash")
	} else if r2 := b.get("/login"); strings.Contains(r2.body, "You are signed out.") {
		t.Errorf("the flash showed twice")
	}
}

func TestPeople_ParentManagesAccounts(t *testing.T) {
	e := newEnvWithFamily(t)
	parent := e.signedIn("dana", parentPW)

	// Create.
	r := parent.postForm("/people", url.Values{
		"username": {"Robin"}, "display_name": {"Robin"}, "role": {"manager"},
		"password": {"robin-password-1"}, "password_confirm": {"robin-password-1"},
	})
	if r.status != http.StatusSeeOther || r.location != "/people" {
		t.Fatalf("create: %d %q %s", r.status, r.location, r.body)
	}
	robin, err := e.store.UserByUsername(context.Background(), "robin")
	if err != nil {
		t.Fatal(err)
	}
	if r := parent.get("/people"); !strings.Contains(r.body, "Account created.") || !strings.Contains(r.body, "robin") {
		t.Errorf("people page after create lacks the flash or the account")
	}
	// Refusals re-render the form, keep the typed fields, never the password.
	r = parent.postForm("/people", url.Values{
		"username": {"robin"}, "display_name": {"Robin Two"}, "role": {"manager"},
		"password": {"robin-password-2"}, "password_confirm": {"robin-password-2"},
	})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "already in use") ||
		!strings.Contains(r.body, `value="Robin Two"`) || strings.Contains(r.body, "robin-password-2") {
		t.Errorf("duplicate username: status %d", r.status)
	}
	r = parent.postForm("/people", url.Values{
		"username": {"casey"}, "display_name": {"Casey"}, "role": {"owner"},
		"password": {"casey-password-1"}, "password_confirm": {"casey-password-1"},
	})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Unknown role") {
		t.Errorf("unknown role: status %d", r.status)
	}

	// Robin signs in on two browsers; a reset by the parent ends both.
	robin1 := e.signedIn("robin", "robin-password-1")
	robin2 := e.signedIn("robin", "robin-password-1")
	path := "/people/" + itoa(robin.ID)
	r = parent.postForm(path+"/password", url.Values{"password": {"robin-password-9"}, "password_confirm": {"robin-password-9"}})
	if r.status != http.StatusSeeOther {
		t.Fatalf("reset: %d %s", r.status, r.body)
	}
	for _, b := range []*browser{robin1, robin2} {
		if r := b.get("/"); r.status != http.StatusSeeOther {
			t.Errorf("a session survived a password reset: %d", r.status)
		}
	}
	if r := e.browser().login("robin", "robin-password-1"); r.status != http.StatusUnprocessableEntity {
		t.Errorf("the old password still works: %d", r.status)
	}
	robin1 = e.signedIn("robin", "robin-password-9")

	// Disable ends the session on its next request; enable allows sign-in.
	if r := parent.postForm(path+"/disable", nil); r.status != http.StatusSeeOther {
		t.Fatalf("disable: %d %s", r.status, r.body)
	}
	if r := robin1.get("/"); r.status != http.StatusSeeOther || r.location != "/login" {
		t.Errorf("disabled account still has a session: %d", r.status)
	}
	if r := parent.get(path); !strings.Contains(r.body, "Enable account") || !strings.Contains(r.body, "Account disabled.") {
		t.Errorf("person page after disable")
	}
	if r := parent.postForm(path+"/enable", nil); r.status != http.StatusSeeOther {
		t.Fatalf("enable: %d", r.status)
	}
	e.signedIn("robin", "robin-password-9")

	// A parent cannot disable themself or reset their own password here.
	dana, _ := e.store.UserByUsername(context.Background(), "dana")
	self := "/people/" + itoa(dana.ID)
	if r := parent.postForm(self+"/disable", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "your own account") {
		t.Errorf("disable self: %d", r.status)
	}
	if r := parent.postForm(self+"/password", url.Values{"password": {"another-password-1"}, "password_confirm": {"another-password-1"}}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("reset own password without the current one: %d", r.status)
	}
	if r := parent.get("/"); r.status != http.StatusOK {
		t.Errorf("the parent lost their session: %d", r.status)
	}

	// Unknown and malformed ids are 404, never a 500.
	for _, id := range []string{"999999", "0", "-1", "abc", "01", "1e3", "9223372036854775808"} {
		if r := parent.get("/people/" + id); r.status != http.StatusNotFound {
			t.Errorf("GET /people/%s: status %d, want 404", id, r.status)
		}
	}

	log := e.audit()
	for _, want := range []string{"dana user.create robin role=manager", "dana user.password robin", "dana user.disable robin", "dana user.enable robin"} {
		if !strings.Contains(log, want) {
			t.Errorf("audit log lacks %q:\n%s", want, log)
		}
	}
	if r := parent.get("/audit"); r.status != http.StatusOK || !strings.Contains(r.body, "user.disable") {
		t.Errorf("audit page: %d", r.status)
	}
}

func TestAccount_ChangeOwnPassword(t *testing.T) {
	e := newEnvWithFamily(t)
	here := e.signedIn("kiddo", kidPW)
	elsewhere := e.signedIn("kiddo", kidPW)
	const newPW = "kiddo-password-2"

	r := here.postForm("/account/password", url.Values{"current_password": {"wrong-password"}, "password": {newPW}, "password_confirm": {newPW}})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "current password is not correct") {
		t.Fatalf("wrong current password: %d", r.status)
	}
	r = here.postForm("/account/password", url.Values{"current_password": {kidPW}, "password": {newPW}, "password_confirm": {newPW + "x"}})
	if r.status != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched new passwords: %d", r.status)
	}
	if r := e.browser().login("kiddo", kidPW); r.status != http.StatusSeeOther {
		t.Fatalf("a refused change altered the password")
	}

	r = here.postForm("/account/password", url.Values{"current_password": {kidPW}, "password": {newPW}, "password_confirm": {newPW}})
	if r.status != http.StatusSeeOther || r.location != "/account" {
		t.Fatalf("change: %d %s", r.status, r.body)
	}
	if r := here.get("/account"); r.status != http.StatusOK || !strings.Contains(r.body, "Password changed.") {
		t.Errorf("this browser lost its session or the flash: %d", r.status)
	}
	if r := elsewhere.get("/"); r.status != http.StatusSeeOther {
		t.Errorf("the other browser kept its session: %d", r.status)
	}
	if r := e.browser().login("kiddo", kidPW); r.status != http.StatusUnprocessableEntity {
		t.Errorf("the old password still works")
	}
	e.signedIn("kiddo", newPW)

	// Guessing the current password from an open session is throttled.
	open := e.signedIn("kiddo", newPW)
	last := 0
	for range 7 {
		last = open.postForm("/account/password", url.Values{"current_password": {"guess-guess-guess"}, "password": {newPW}, "password_confirm": {newPW}}).status
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("seventh wrong current password: status %d, want 429", last)
	}
}

func TestPages_EscapeNamesAndKeepThemOutOfScript(t *testing.T) {
	e := newEnvWithFamily(t)
	const evil = `<script>alert(1)</script>'"}; alert(2); x='`
	addUser(t, e.store, "evil", evil, store.RoleManager, kidPW)
	u, _ := e.store.UserByUsername(context.Background(), "evil")

	parent := e.signedIn("dana", parentPW)
	evilB := e.signedIn("evil", kidPW)
	pages := map[string]response{
		"parent /people":      parent.get("/people"),
		"parent /people/{id}": parent.get("/people/" + itoa(u.ID)),
		"own /":               evilB.get("/"),
		"own /account":        evilB.get("/account"),
	}
	alpineAttr := regexp.MustCompile(`(?s)\s(?:x-[a-z:.-]+|:[a-z-]+|@[a-z.:-]+)="([^"]*)"`)
	for name, r := range pages {
		if r.status != http.StatusOK {
			t.Errorf("%s: status %d", name, r.status)
			continue
		}
		if strings.Contains(r.body, "<script>alert(1)") {
			t.Errorf("%s: the name was written unescaped", name)
		}
		if !strings.Contains(r.body, "&lt;script&gt;alert(1)") {
			t.Errorf("%s: the escaped name is not on the page; the test is not reaching it", name)
		}
		// No Alpine expression may contain page data: Alpine evaluates them.
		for _, m := range alpineAttr.FindAllStringSubmatch(r.body, -1) {
			if strings.Contains(m[1], "alert") {
				t.Errorf("%s: the name is inside an Alpine expression: %s", name, m[0])
			}
		}
	}
}

func TestSecurity_HeadersCrossOriginAndBodyCap(t *testing.T) {
	e := newEnvWithFamily(t)
	b := e.browser()
	r := b.get("/login")
	csp := r.header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self' 'unsafe-eval'", "frame-ancestors 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("CSP allows inline script or style: %s", csp)
	}
	if r.header.Get("X-Content-Type-Options") != "nosniff" || r.header.Get("X-Frame-Options") != "DENY" || r.header.Get("Cache-Control") != "no-store" {
		t.Errorf("missing security headers: %v", r.header)
	}
	// No inline script or style anywhere in a page: the CSP would block it.
	parent := e.signedIn("dana", parentPW)
	for _, p := range []string{"/", "/account", "/people", "/people/new", "/audit"} {
		body := parent.get(p).body
		if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]`).MatchString(body) || strings.Contains(body, "<style") || regexp.MustCompile(`\sstyle="`).MatchString(body) || regexp.MustCompile(`\son[a-z]+="`).MatchString(body) {
			t.Errorf("%s contains inline script, style or an on* handler", p)
		}
	}

	// A cross-site form post is refused before it reaches sign-in.
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/login", strings.NewReader(url.Values{"username": {"dana"}, "password": {parentPW}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	if r := e.browser().do(req); r.status != http.StatusForbidden {
		t.Errorf("cross-site sign-in post: status %d, want 403", r.status)
	}

	// An oversized form is refused, not read.
	big := url.Values{"username": {"dana"}, "password": {strings.Repeat("x", maxFormBytes+1)}}
	if r := e.browser().post("/login", big); r.status != http.StatusBadRequest {
		t.Errorf("oversized form: status %d, want 400", r.status)
	}
}

func TestStatic_VersionedAssets(t *testing.T) {
	e := newEnvWithFamily(t)
	b := e.browser()
	page := b.get("/login").body
	m := regexp.MustCompile(`href="(/static/css/tw\.css\?v=[0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the page does not link a versioned stylesheet")
	}
	r := b.get(m[1])
	if r.status != http.StatusOK || !strings.Contains(r.header.Get("Cache-Control"), "immutable") || !strings.HasPrefix(r.header.Get("Content-Type"), "text/css") {
		t.Errorf("versioned stylesheet: %d %v", r.status, r.header)
	}
	// The compiled stylesheet carries the classes the templates rely on.
	for _, class := range []string{".btn-primary", ".pill-success", ".banner-error", ".field", "lg\\:mini\\:w-18", ".dark\\:bg-slate-950"} {
		if !strings.Contains(r.body, class) {
			t.Errorf("tw.css lacks %s: run `make css` and commit the result", class)
		}
	}
	if r := b.get("/static/css/tw.css"); !strings.Contains(r.header.Get("Cache-Control"), "no-cache") || r.header.Get("ETag") == "" {
		t.Errorf("unversioned asset must revalidate: %v", r.header)
	}
	for _, p := range []string{"/static/", "/static/css/", "/static/nope.js", "/static/..%2fembed.go", "/static/js/..%2f..%2fembed.go", "/static/js"} {
		if r := b.get(p); r.status != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", p, r.status)
		}
	}
	// The router cleans a dotted path itself and redirects out of /static/;
	// the target is not a file this server has.
	if r := b.get("/static/../embed.go"); r.status == http.StatusOK {
		t.Errorf("a dotted path served a file: %d", r.status)
	} else if r.location != "" {
		if r2 := b.get(r.location); r2.status != http.StatusNotFound {
			t.Errorf("the cleaned path %s answered %d, want 404", r.location, r2.status)
		}
	}
	for _, p := range []string{"js/app.js", "js/prepaint.js", "vendor/alpine.min.js", "fonts/inter-latin-wght-normal.woff2"} {
		if r := b.get("/static/" + p); r.status != http.StatusOK {
			t.Errorf("GET /static/%s: status %d", p, r.status)
		}
	}
	if r := b.get("/healthz"); r.status != http.StatusOK || r.body != "ok\n" {
		t.Errorf("healthz: %d %q", r.status, r.body)
	}
}

func itoa(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{digits[n%10]}, b...)
	}
	return string(b)
}
