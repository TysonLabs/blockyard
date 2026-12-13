package web

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TysonLabs/blockyard/internal/modrinth"
	"github.com/TysonLabs/blockyard/internal/store"
)

// fakeCatalogue is a catalogue with one project. The file it serves can be
// swapped, to play a catalogue that sends something else than it announced.
type fakeCatalogue struct {
	mu        sync.Mutex
	down      bool
	serve     []byte // nil = the announced file
	downloads int
	searches  int
	calls     int
	// mods and sides add more catalogue entries: versions by version id,
	// and what a player's game needs by project id.
	mods  map[string]modrinth.Version
	sides map[string]string
}

var fakeJar = []byte("PK-luckperms-jar")

func jarSum(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }

func (c *fakeCatalogue) project() *modrinth.Project {
	return &modrinth.Project{ID: "Vebnzrzj", Slug: "luckperms", Title: "LuckPerms <b>", Author: "lucko",
		Description: "A permissions plugin", License: "MIT", Downloads: 4200}
}

func (c *fakeCatalogue) version(loader string) modrinth.Version {
	return modrinth.Version{ID: "kDV5uNjT", ProjectID: "Vebnzrzj", VersionNumber: "5.5.0", Type: "release", Loaders: []string{loader},
		GameVersions: []string{"1.21.3", "1.21.4"}, Filename: "LuckPerms-5.5.0.jar", URL: "https://cdn.modrinth.com/data/Vebnzrzj/LuckPerms-5.5.0.jar",
		SHA512: jarSum(fakeJar), Size: int64(len(fakeJar))}
}

func (c *fakeCatalogue) isDown() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.down
}

func (c *fakeCatalogue) Search(_ context.Context, query, loader, _ string) ([]modrinth.Project, error) {
	c.mu.Lock()
	c.searches++
	c.calls++
	c.mu.Unlock()
	if c.isDown() {
		return nil, modrinth.ErrUnavailable
	}
	if !strings.Contains("luckperms", strings.ToLower(query)) {
		return nil, nil
	}
	return []modrinth.Project{*c.project()}, nil
}

func (c *fakeCatalogue) ProjectByID(_ context.Context, id string) (*modrinth.Project, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.isDown() {
		return nil, modrinth.ErrUnavailable
	}
	c.mu.Lock()
	side, ok := c.sides[id]
	c.mu.Unlock()
	if ok {
		return &modrinth.Project{ID: id, Slug: "p-" + id, Title: "Project " + id, ClientSide: side}, nil
	}
	if id != "Vebnzrzj" {
		return nil, modrinth.ErrNotFound
	}
	return c.project(), nil
}

func (c *fakeCatalogue) Versions(_ context.Context, id, loader, _ string) ([]modrinth.Version, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if id != "Vebnzrzj" {
		return nil, modrinth.ErrNotFound
	}
	if loader != "paper" {
		return nil, nil
	}
	return []modrinth.Version{c.version(loader)}, nil
}

func (c *fakeCatalogue) VersionByID(_ context.Context, id string) (*modrinth.Version, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	if c.isDown() {
		return nil, modrinth.ErrUnavailable
	}
	c.mu.Lock()
	mod, ok := c.mods[id]
	c.mu.Unlock()
	if ok {
		return &mod, nil
	}
	if id != "kDV5uNjT" {
		return nil, modrinth.ErrNotFound
	}
	v := c.version("paper")
	return &v, nil
}

func (c *fakeCatalogue) Download(_ context.Context, rawURL, dir, wantSHA512 string, wantSize, _ int64) (string, error) {
	c.mu.Lock()
	c.downloads++
	body := c.serve
	c.mu.Unlock()
	if body == nil {
		body = fakeJar
	}
	if jarSum(body) != wantSHA512 || int64(len(body)) != wantSize {
		return "", modrinth.ErrBadFile
	}
	path := filepath.Join(dir, wantSHA512+".jar")
	return path, os.WriteFile(path, body, 0o600)
}

func TestAddons_KidAsksParentApprovesServerUses(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	if r := parent.postForm("/settings", settingsForm(nil)); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	if r := kid.postForm("/servers", serverFields("Survival", nil)); r.status != http.StatusSeeOther {
		t.Fatalf("create: %d %s", r.status, r.body)
	}

	// The kid finds it in the catalogue.
	if r := kid.get("/addons/find?q=luck&loader=paper"); r.status != http.StatusOK || !strings.Contains(r.body, "LuckPerms &lt;b&gt;") || strings.Contains(r.body, "LuckPerms <b>") ||
		!strings.Contains(r.body, `href="/addons/find/Vebnzrzj?loader=paper`) {
		t.Fatalf("search: %d", r.status)
	}
	if r := kid.get("/addons/find/Vebnzrzj?loader=paper"); r.status != http.StatusOK || !strings.Contains(r.body, `value="kDV5uNjT"`) || !strings.Contains(r.body, "Ask a parent") {
		t.Fatalf("project page: %d", r.status)
	}
	if r := kid.get("/addons/find/Vebnzrzj?loader=fabric"); r.status != http.StatusOK || !strings.Contains(r.body, "No version of this fits Fabric servers") {
		t.Fatalf("project page without a fitting version: %d", r.status)
	}
	for _, bad := range []string{"/addons/find?loader=forge", "/addons/find/..%2Fx", "/addons/find/Nope1234?loader=paper"} {
		if r := kid.get(bad); r.status != http.StatusBadRequest && r.status != http.StatusNotFound {
			t.Errorf("GET %s = %d", bad, r.status)
		}
	}

	// A request names only the version. A URL or checksum the browser
	// adds is not used.
	ask := url.Values{"version_id": {"kDV5uNjT"}, "loader": {"paper"}, "reason": {"ranks for my friends"},
		"url": {"https://evil.example/x.jar"}, "sha512": {strings.Repeat("0", 128)}, "filename": {"evil.jar"}}
	if r := kid.postForm("/addons/requests", url.Values{"version_id": {"kDV5uNjT"}, "loader": {"paper"}, "reason": {" "}}); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "why you want it") {
		t.Fatalf("request without a reason: %d", r.status)
	}
	if r := kid.postForm("/addons/requests", ask); r.status != http.StatusSeeOther {
		t.Fatalf("request: %d %s", r.status, r.body)
	}
	if r := kid.postForm("/addons/requests", ask); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "already asked") {
		t.Fatalf("second request: %d", r.status)
	}
	reqs, err := e.store.ListAddonRequests(context.Background(), true)
	if err != nil || len(reqs) != 1 {
		t.Fatalf("pending = %v, %v", reqs, err)
	}
	req := reqs[0]
	if req.URL != "https://cdn.modrinth.com/data/Vebnzrzj/LuckPerms-5.5.0.jar" || req.SHA512 != jarSum(fakeJar) || req.Filename != "LuckPerms-5.5.0.jar" || req.RequestedName != "kiddo" {
		t.Fatalf("request took facts from the browser: %+v", req)
	}
	rid := itoa(req.ID)

	// The kid sees it waiting, without the buttons, and cannot decide.
	if r := kid.get("/addons"); !strings.Contains(r.body, "Waiting for a parent") || !strings.Contains(r.body, "ranks for my friends") || strings.Contains(r.body, "/approve") {
		t.Fatal("kid's library page is wrong")
	}
	for _, p := range []string{"/library/requests/" + rid + "/approve", "/library/requests/" + rid + "/decline", "/library/1/retire"} {
		if r := kid.postForm(p, nil); r.status != http.StatusForbidden {
			t.Fatalf("kid POST %s = %d", p, r.status)
		}
	}
	// Nothing is in the library yet, so the server has nothing to add.
	sv, _ := e.store.ListServers(context.Background(), false)
	sid := itoa(sv[0].ID)
	if r := kid.postForm("/servers/"+sid+"/addons", url.Values{"addon_id": {"1"}}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("add before approval: %d", r.status)
	}

	// A catalogue that sends another file than it announced: nothing is added.
	e.cat.mu.Lock()
	e.cat.serve = []byte("PK-something-else")
	e.cat.mu.Unlock()
	if r := parent.postForm("/library/requests/"+rid+"/approve", nil); r.status != http.StatusBadGateway || !strings.Contains(r.body, "not the one that was asked for") {
		t.Fatalf("approve with a swapped file: %d", r.status)
	}
	if lib, _ := e.store.ListAddons(context.Background()); len(lib) != 0 {
		t.Fatal("a swapped file reached the library")
	}
	if left, _ := os.ReadDir(e.addonDir); len(left) != 0 {
		t.Fatalf("a swapped file was kept: %v", left)
	}
	e.cat.mu.Lock()
	e.cat.serve = nil
	e.cat.mu.Unlock()

	if r := parent.get("/addons"); !strings.Contains(r.body, `action="/library/requests/`+rid+`/approve"`) || !strings.Contains(r.body, "4200 downloads") {
		t.Fatal("parent does not see the request with its facts")
	}
	if r := parent.postForm("/library/requests/"+rid+"/approve", nil); r.status != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	if r := parent.postForm("/library/requests/"+rid+"/approve", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("second approve: %d", r.status)
	}
	lib, _ := e.store.ListAddons(context.Background())
	if len(lib) != 1 {
		t.Fatalf("library = %+v", lib)
	}
	a := lib[0]
	if got, err := os.ReadFile(filepath.Join(e.addonDir, a.SHA512+".jar")); err != nil || string(got) != string(fakeJar) {
		t.Fatalf("library file: %v", err)
	}

	// The kid puts it on the server; the next start carries it.
	if r := kid.get("/servers/" + sid); !strings.Contains(r.body, "Add from the library") || !strings.Contains(r.body, "LuckPerms &lt;b&gt; 5.5.0") {
		t.Fatal("server page does not offer the add-on")
	}
	if r := kid.postForm("/servers/"+sid+"/addons", url.Values{"addon_id": {itoa(a.ID)}}); r.status != http.StatusSeeOther {
		t.Fatalf("add to server: %d %s", r.status, r.body)
	}
	if r := kid.postForm("/servers/"+sid+"/start", nil); r.status != http.StatusSeeOther {
		t.Fatalf("start: %d", r.status)
	}
	e.settle()
	spec, running, ok := e.rt.Container(e.mgr.ContainerName(sv[0].ID))
	if !ok || !running || len(spec.Files) != 1 || spec.Files[0].HostPath != filepath.Join(e.addonDir, a.SHA512+".jar") {
		t.Fatalf("container: %v %v %+v", ok, running, spec.Files)
	}
	want := "PLUGINS=/blockyard-addons/" + a.ContainerName()
	found := false
	for _, kv := range spec.Env {
		found = found || kv == want
	}
	if !found {
		t.Fatalf("env has no %q: %v", want, spec.Env)
	}

	// The parent takes it out; the server page no longer has it.
	if r := parent.postForm("/library/"+itoa(a.ID)+"/retire", nil); r.status != http.StatusSeeOther {
		t.Fatalf("retire: %d", r.status)
	}
	if r := kid.get("/servers/" + sid); !strings.Contains(r.body, "This server uses no add-ons") || strings.Contains(r.body, "Add from the library") {
		t.Fatal("server page still shows a retired add-on")
	}
	if r := kid.postForm("/servers/"+sid+"/addons", url.Values{"addon_id": {itoa(a.ID)}}); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "no longer in the library") {
		t.Fatalf("add a retired add-on: %d", r.status)
	}
	log := e.audit()
	for _, action := range []string{"addon.request", "addon.approve", "server.addon_add", "addon.retire"} {
		if !strings.Contains(log, action) {
			t.Errorf("audit has no %s", action)
		}
	}
}

func TestAddons_CatalogueDownAndSearchLimit(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	// The library page does not need the catalogue.
	e.cat.mu.Lock()
	e.cat.down = true
	e.cat.mu.Unlock()
	if r := kid.get("/addons"); r.status != http.StatusOK {
		t.Fatalf("library with the catalogue down: %d", r.status)
	}
	if r := kid.get("/addons/find?q=luck"); r.status != http.StatusBadGateway || !strings.Contains(r.body, "not answering") {
		t.Fatalf("search with the catalogue down: %d", r.status)
	}
	if r := kid.postForm("/addons/requests", url.Values{"version_id": {"kDV5uNjT"}, "loader": {"paper"}, "reason": {"x"}}); r.status != http.StatusBadGateway {
		t.Fatalf("request with the catalogue down: %d", r.status)
	}
	if reqs, _ := e.store.ListAddonRequests(context.Background(), true); len(reqs) != 0 {
		t.Fatal("a request was stored without the catalogue's answer")
	}
	// The form without a search does not call the catalogue.
	before := e.cat.searches
	if r := kid.get("/addons/find"); r.status != http.StatusOK || e.cat.searches != before {
		t.Fatalf("empty form: %d, %d searches", r.status, e.cat.searches-before)
	}
	// Many searches in a short time are held back.
	e.cat.mu.Lock()
	e.cat.down = false
	e.cat.mu.Unlock()
	limited := false
	for i := 0; i < gateCalls+2; i++ {
		if r := kid.get("/addons/find?q=luck"); r.status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("searches were never held back")
	}
	_ = store.MaxAddonBytes
}

func TestAddons_CatalogueLimitCountsEveryRemoteCall(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	now := time.Now()
	for i := 0; i < gateCalls-1; i++ {
		e.srv.gate.calls = append(e.srv.gate.calls, now)
	}
	if r := kid.get("/addons/find/Vebnzrzj?loader=paper"); r.status != http.StatusTooManyRequests {
		t.Fatalf("two-call project page with one catalogue call left = %d, want %d", r.status, http.StatusTooManyRequests)
	}
	e.cat.mu.Lock()
	calls := e.cat.calls
	e.cat.mu.Unlock()
	if calls != 1 {
		t.Fatalf("catalogue received %d calls after the limit, want 1", calls)
	}
}

func TestMCVersions(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"24w14a", "1.21-rc1"}, ""},
		{[]string{"1.21.4"}, "1.21.4"},
		{[]string{"1.21.4", "1.21.3"}, "1.21.3, 1.21.4"},
		{[]string{"1.9.1", "1.21.4", "1.9", "1.8.8", "1.10", "24w14a"}, "1.8.8 to 1.21.4"},
		{[]string{"1.21", "1.20.6", "1.21.1"}, "1.20.6, 1.21, 1.21.1"},
	} {
		if got := mcVersions(c.in); got != c.want {
			t.Errorf("mcVersions(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
