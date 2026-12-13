package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TysonLabs/blockyard/internal/modrinth"
	"github.com/TysonLabs/blockyard/internal/store"
)

type fakeLoaders struct{ down atomic.Bool }

func (f *fakeLoaders) LatestLoader(context.Context) (string, error) {
	if f.down.Load() {
		return "", errors.New("down")
	}
	return "0.20.1", nil
}

// addMod puts a Fabric mod in the library and in the catalogue.
func (e *env) addMod(name, projectID, versionID, side string) *store.Addon {
	e.t.Helper()
	ctx := context.Background()
	file := store.AddonFile{ProjectID: projectID, VersionID: versionID, Slug: strings.ToLower(name), Title: name + " <mod>", License: "MIT", VersionNumber: "1.0",
		Loader: "fabric", GameVersions: []string{"1.21.4"}, Filename: name + "-1.0.jar", SHA512: strings.Repeat(versionID[:2], 64), Size: 1000}
	link := "https://cdn.modrinth.com/data/" + projectID + "/versions/" + versionID + "/" + name + "-1.0.jar"
	req, err := e.store.RequestAddon(ctx, store.Actor{Name: "kiddo"}, store.NewAddonRequest{AddonFile: file, Summary: "s", URL: link, Reason: "r"})
	if err != nil {
		e.t.Fatal(err)
	}
	a, err := e.store.ApproveAddonRequest(ctx, store.Actor{Name: "dana"}, req.ID, file.SHA512, file.Size)
	if err != nil {
		e.t.Fatal(err)
	}
	e.cat.mu.Lock()
	if e.cat.mods == nil {
		e.cat.mods, e.cat.sides = map[string]modrinth.Version{}, map[string]string{}
	}
	e.cat.mods[versionID] = modrinth.Version{ID: versionID, ProjectID: projectID, VersionNumber: "1.0", Filename: file.Filename, URL: link,
		SHA512: file.SHA512, SHA1: strings.Repeat(versionID[:2], 20), Size: file.Size}
	e.cat.sides[projectID] = side
	e.cat.mu.Unlock()
	return a
}

func TestJoinPage_PublishAndServe(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	ctx := context.Background()
	settings := func(join string) {
		t.Helper()
		f := settingsForm(func(f url.Values) {
			f.Set("public_host", "play.example.net")
			f.Set("allow_partial_chat", "1")
			f.Set("allow_join_pages", join)
		})
		if r := parent.postForm("/settings", f); r.status != http.StatusSeeOther {
			t.Fatalf("settings: %d", r.status)
		}
		// The file port is set in the store only: this test opens no real port.
		set, _ := e.store.Settings(ctx)
		set.FilesPort = 8123
		if _, err := e.store.SaveSettings(ctx, store.Actor{Name: "dana"}, set); err != nil {
			t.Fatal(err)
		}
	}
	settings("")
	if r := kid.postForm("/servers", serverFields("Kid's world!", func(f url.Values) { f.Set("kind", "fabric"); f.Set("version", "1.21.4") })); r.status != http.StatusSeeOther {
		i := strings.Index(r.body, `role="alert"`)
		t.Fatalf("create: %d %s", r.status, r.body[max(i, 0):min(len(r.body), max(i, 0)+400)])
	}
	pub := httptest.NewServer(e.srv.Files().Handler())
	defer pub.Close()
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Get(pub.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	// The parent's switch is off: no page can be made.
	if page := kid.get("/servers/1"); !strings.Contains(page.body, "A parent has not allowed join pages") || strings.Contains(page.body, "Publish a join page") {
		t.Fatal("the server page offers a join page without the parent's switch")
	}
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "has not allowed join pages") {
		t.Fatalf("publish without the switch: %d", r.status)
	}
	if j, _ := e.store.JoinByServer(ctx, 1); j != nil {
		t.Fatal("a page was made without the switch")
	}
	settings("1")

	// A server without mods: a page, no modpack file.
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusSeeOther {
		t.Fatalf("publish: %d", r.status)
	}
	j, _ := e.store.JoinByServer(ctx, 1)
	link := "/j/" + j.PublicID
	page := kid.get("/servers/1")
	if !strings.Contains(page.body, "http://play.example.net:8123"+link) || !strings.Contains(page.body, "Update the page") {
		t.Fatal("the server page does not show the link")
	}
	resp, body := get(link)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") ||
		!strings.Contains(body, "Join Kid&#39;s world!") || !strings.Contains(body, "<strong>1.21.4</strong>") ||
		!strings.Contains(body, "<code>play.example.net</code>") || !strings.Contains(body, "You need no mods.") || strings.Contains(body, ".mrpack") {
		t.Fatalf("public page: %d\n%s", resp.StatusCode, body)
	}
	// The page runs nothing, posts nothing and names nobody.
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "style-src 'self'", "form-action 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("page policy %q lacks %q", csp, want)
		}
	}
	for _, bad := range []string{"<script", "<form", "<input", "kiddo", "Kiddo", "dana", "csrf", "/servers/", "Set-Cookie"} {
		if strings.Contains(body, bad) {
			t.Errorf("the public page holds %q", bad)
		}
	}
	if len(resp.Cookies()) != 0 || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("public page headers: %v", resp.Header)
	}
	if resp, body := get("/j/join.css"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") || !strings.Contains(body, "font:") {
		t.Fatalf("stylesheet: %d", resp.StatusCode)
	}
	for _, path := range []string{link + ".mrpack", "/j/", "/j/" + strings.Repeat("0", 32), "/j/" + j.PublicID + "/x", "/j/" + strings.ToUpper(j.PublicID), "/j/1", link + ".zip", "/j/../login", "/j/join.css/x"} {
		if resp, _ := get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	if req, _ := http.NewRequest("POST", pub.URL+link, strings.NewReader("x=1")); true {
		resp, _ := http.DefaultClient.Do(req)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("POST to a join page: %d", resp.StatusCode)
		}
		resp.Body.Close()
	}

	// Mods: one a game needs, one it can use, one for the server alone.
	need := e.addMod("Critters", "AAAAAAA1", "aaVERS01", "required")
	can := e.addMod("Fastmath", "BBBBBBB2", "bbVERS02", "optional")
	only := e.addMod("Ranks", "CCCCCCC3", "ccVERS03", "unsupported")
	for _, a := range []*store.Addon{need, can, only} {
		if err := e.store.AddServerAddon(ctx, store.Actor{Name: "kiddo"}, 1, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	// The old page is out of date: it says so and hands out nothing.
	if _, body := get(link); !strings.Contains(body, "not up to date yet") || strings.Contains(body, "Critters") {
		t.Fatalf("out-of-date page:\n%s", body)
	}
	if page := kid.get("/servers/1"); !strings.Contains(page.body, "changed since the page was published") {
		t.Fatal("the server page does not say that the join page is out of date")
	}

	// What stops a modpack file: Fabric's list, the catalogue, a changed file.
	e.loaders.down.Store(true)
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Fabric versions could not be fetched") {
		t.Fatalf("publish without Fabric's list: %d", r.status)
	}
	e.loaders.down.Store(false)
	e.cat.mu.Lock()
	e.cat.down = true
	e.cat.mu.Unlock()
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Modrinth") {
		t.Fatalf("publish without the catalogue: %d", r.status)
	}
	e.cat.mu.Lock()
	e.cat.down = false
	changed := e.cat.mods["aaVERS01"]
	good := changed
	changed.SHA512 = strings.Repeat("9", 128)
	e.cat.mods["aaVERS01"] = changed
	e.cat.mu.Unlock()
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "no longer offers the approved file") {
		t.Fatalf("publish with a changed catalogue file: %d", r.status)
	}
	e.cat.mu.Lock()
	e.cat.mods["aaVERS01"] = good
	e.cat.mu.Unlock()
	if _, body := get(link); !strings.Contains(body, "not up to date yet") {
		t.Fatal("a refused update changed the public page")
	}

	// Update: the same link, now with the mods and the modpack file.
	if r := kid.postForm("/servers/1/join", nil); r.status != http.StatusSeeOther {
		t.Fatalf("update: %d", r.status)
	}
	if again, _ := e.store.JoinByServer(ctx, 1); again.PublicID != j.PublicID || !again.HasModpack || again.Doc.ServerOnly != 1 || again.Doc.Loader != "0.20.1" {
		t.Fatalf("updated page = %+v", again)
	}
	_, body = get(link)
	if !strings.Contains(body, `href="`+link+`.mrpack"`) || !strings.Contains(body, "Critters &lt;mod&gt;") || !strings.Contains(body, "Fastmath &lt;mod&gt;") ||
		strings.Contains(body, "Ranks") || !strings.Contains(body, "Fabric 0.20.1") || !strings.Contains(body, `href="https://modrinth.com/mod/critters"`) {
		t.Fatalf("page with mods:\n%s", body)
	}
	resp, body = get(link + ".mrpack")
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("modpack: %d", resp.StatusCode)
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil || len(zr.File) != 1 {
		t.Fatalf("modpack zip: %v", err)
	}
	rc, _ := zr.File[0].Open()
	raw, _ := io.ReadAll(rc)
	var index struct {
		Name         string            `json:"name"`
		Dependencies map[string]string `json:"dependencies"`
		Files        []struct {
			Path      string            `json:"path"`
			Env       map[string]string `json:"env"`
			Downloads []string          `json:"downloads"`
			Hashes    map[string]string `json:"hashes"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	if index.Name != "Kid's world!" || index.Dependencies["minecraft"] != "1.21.4" || index.Dependencies["fabric-loader"] != "0.20.1" || len(index.Files) != 2 ||
		index.Files[0].Path != "mods/Critters-1.0.jar" || index.Files[0].Env["client"] != "required" || index.Files[0].Hashes["sha512"] != need.SHA512 ||
		index.Files[0].Downloads[0] != "https://cdn.modrinth.com/data/AAAAAAA1/versions/aaVERS01/Critters-1.0.jar" ||
		index.Files[1].Path != "mods/Fastmath-1.0.jar" || index.Files[1].Env["client"] != "optional" {
		t.Fatalf("modpack index = %s", raw)
	}
	if !strings.Contains(e.audit(), "server.join_page") {
		t.Fatal("publishing is not in the audit log")
	}

	// The server changes again: the modpack file is not handed out.
	if err := e.store.RemoveServerAddon(ctx, store.Actor{Name: "kiddo"}, 1, can.ID); err != nil {
		t.Fatal(err)
	}
	if resp, _ := get(link + ".mrpack"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an out-of-date modpack was served: %d", resp.StatusCode)
	}

	// The parent turns the switch off: the link is dead at once.
	settings("")
	for _, path := range []string{link, link + ".mrpack"} {
		if resp, _ := get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s with the switch off: %d", path, resp.StatusCode)
		}
	}
	if page := kid.get("/servers/1"); !strings.Contains(page.body, "A parent turned join pages off") || strings.Contains(page.body, "Update the page</button>") {
		t.Fatal("the server page does not say that the page is off")
	}
	settings("1")
	if resp, _ := get(link); resp.StatusCode != http.StatusOK {
		t.Fatalf("page after the switch is on again: %d", resp.StatusCode)
	}

	// Remove: the link is dead, and a new page gets a new link.
	if r := kid.postForm("/servers/1/join/off", nil); r.status != http.StatusSeeOther {
		t.Fatalf("remove: %d", r.status)
	}
	if resp, _ := get(link); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("removed page: %d", resp.StatusCode)
	}
	kid.postForm("/servers/1/join", nil)
	fresh, _ := e.store.JoinByServer(ctx, 1)
	if fresh == nil || fresh.PublicID == j.PublicID {
		t.Fatal("a new page has the old link")
	}
	// A deleted server has no page.
	kid.postForm("/servers/1/stop", nil)
	if r := kid.postForm("/servers/1/delete", nil); r.status != http.StatusSeeOther {
		t.Fatalf("delete server: %d", r.status)
	}
	if resp, _ := get("/j/" + fresh.PublicID); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("page of a deleted server: %d", resp.StatusCode)
	}
}
