package web

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/TysonLabs/blockyard/internal/store"
)

func TestFiles_PublicListenerServesOnlyLibraryPacks(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	ctx := context.Background()
	data := packZip(t, "pack.mcmeta", goodMeta, "assets/a.png", "x")
	if r := kid.upload("/packs", kid.csrf(), "Kid pack", "k.zip", data); r.status != http.StatusSeeOther {
		t.Fatalf("import: %d", r.status)
	}
	p, _ := e.store.PackByID(ctx, 1)

	pub := httptest.NewServer(e.srv.Files().Handler())
	defer pub.Close()
	get := func(method, path string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, pub.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	link := "/p/" + p.PublicID + ".zip"
	// A pack that waits for a parent is not there.
	if resp, _ := get("GET", link); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a waiting pack was served: %d", resp.StatusCode)
	}
	if r := parent.postForm("/library/packs/1/approve", nil); r.status != http.StatusSeeOther {
		t.Fatalf("approve: %d", r.status)
	}
	resp, body := get("GET", link)
	if resp.StatusCode != http.StatusOK || body != string(data) || resp.Header.Get("Content-Type") != "application/zip" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Content-Length") != strconv.Itoa(len(data)) || len(resp.Cookies()) != 0 {
		t.Fatalf("pack: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, body := get("HEAD", link); resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Fatalf("HEAD: %d", resp.StatusCode)
	}
	// Nothing else is on the listener: no portal page, no other name.
	for _, path := range []string{"/", "/login", "/setup", "/packs", "/packs/1/download", "/static/css/tw.css", "/p/", "/p/" + p.PublicID,
		"/p/" + p.SHA256 + ".zip", "/p/1.zip", "/p/" + strings.ToUpper(p.PublicID) + ".zip", "/p/../p/" + p.PublicID + ".zip", "/p/" + p.PublicID + ".zip/x",
		"/x/p/" + p.PublicID + ".zip", "/p/%2e%2e/" + p.PublicID + ".zip"} {
		if resp, body := get("GET", path); resp.StatusCode != http.StatusNotFound || strings.Contains(body, "Blockyard") {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if resp, _ := get(method, link); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", method, resp.StatusCode)
		}
	}
	// Out of the library means gone from the listener.
	if r := parent.postForm("/library/packs/1/retire", nil); r.status != http.StatusSeeOther {
		t.Fatalf("retire: %d", r.status)
	}
	if resp, _ := get("GET", link); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a retired pack was served: %d", resp.StatusCode)
	}
}

// The listener follows the setting: it opens, moves and closes, and a
// port that is taken is reported, not fatal.
func TestFiles_ListenerFollowsTheSetting(t *testing.T) {
	e := newEnvWithFamily(t)
	parent := e.signedIn("dana", parentPW)
	files := e.srv.Files()
	defer files.Close()
	reach := func(port int) bool {
		resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/nothing")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusNotFound
	}
	// Hold both ports while they are chosen, so they are two ports.
	la, _ := net.Listen("tcp", "127.0.0.1:0")
	lb, _ := net.Listen("tcp", "127.0.0.1:0")
	a, b := la.Addr().(*net.TCPAddr).Port, lb.Addr().(*net.TCPAddr).Port
	la.Close()
	lb.Close()
	save := func(port int) response {
		return parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("files_port", strconv.Itoa(port)); f.Set("public_host", "play.example.net") }))
	}
	if r := save(a); r.status != http.StatusSeeOther || !reach(a) {
		t.Fatalf("open on %d: %d, reachable %v", a, r.status, reach(a))
	}
	if r := save(b); r.status != http.StatusSeeOther || reach(a) || !reach(b) {
		t.Fatalf("move to %d: %d, old %v, new %v", b, r.status, reach(a), reach(b))
	}
	// A port another program holds: the save stands, the page says why.
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	busy := taken.Addr().(*net.TCPAddr).Port
	if r := save(busy); r.status != http.StatusSeeOther {
		t.Fatalf("save a taken port: %d", r.status)
	}
	if page := parent.get("/settings"); !strings.Contains(page.body, "could not open port "+strconv.Itoa(busy)) {
		t.Fatal("the settings page does not say that the port could not be opened")
	}
	if r := save(0); r.status != http.StatusSeeOther || reach(b) {
		t.Fatalf("off: %d, still reachable %v", r.status, reach(b))
	}
	if page := parent.get("/settings"); strings.Contains(page.body, "could not open port") {
		t.Fatal("the port error stays after the listener is turned off")
	}
	// The server port range and low ports are refused.
	for _, port := range []int{80, 25565} {
		if r := save(port); r.status != http.StatusUnprocessableEntity {
			t.Errorf("file port %d: %d", port, r.status)
		}
	}
	kid := e.signedIn("kiddo", kidPW)
	if r := kid.postForm("/settings", settingsForm(func(f url.Values) { f.Set("files_port", strconv.Itoa(a)) })); r.status != http.StatusForbidden {
		t.Fatalf("kid sets the file port: %d", r.status)
	}
}

func TestServerPack_ChooseAndStart(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	ctx := context.Background()
	if r := parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("public_host", "play.example.net") })); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	if r := kid.postForm("/servers", serverFields("Survival", nil)); r.status != http.StatusSeeOther {
		t.Fatalf("create: %d", r.status)
	}
	sv, _ := e.store.ListServers(ctx, false)
	base := "/servers/" + itoa(sv[0].ID)
	kid.upload("/packs", kid.csrf(), "Waiting", "w.zip", packZip(t, "pack.mcmeta", goodMeta, "assets/a.png", "1"))
	parent.upload("/packs", parent.csrf(), "Library <pack>", "l.zip", packZip(t, "pack.mcmeta", goodMeta, "assets/a.png", "2"))
	lib, _ := e.store.PackByID(ctx, 2)

	page := kid.get(base)
	if !strings.Contains(page.body, "Library &lt;pack&gt;") || strings.Contains(page.body, ">Waiting (") {
		t.Fatal("the server page must offer the library pack and not the waiting one")
	}
	for _, bad := range []string{"1", "99", "-1", "x", ""} {
		if r := kid.postForm(base+"/pack", url.Values{"pack_id": {bad}}); r.status != http.StatusUnprocessableEntity {
			t.Errorf("pack_id %q: %d", bad, r.status)
		}
	}
	if r := kid.postForm(base+"/pack", url.Values{"pack_id": {"2"}, "required": {"1"}}); r.status != http.StatusSeeOther {
		t.Fatalf("choose: %d", r.status)
	}
	// No file port yet: the page says so, and a start sends no pack.
	if page := kid.get(base); !strings.Contains(page.body, "Players do not get this pack yet") {
		t.Fatal("the page does not say that the file port is missing")
	}
	custom := func() string {
		t.Helper()
		e.settle()
		spec, _, ok := e.rt.Container(e.mgr.ContainerName(sv[0].ID))
		if !ok {
			t.Fatal("no container")
		}
		for _, kv := range spec.Env {
			if strings.HasPrefix(kv, "CUSTOM_SERVER_PROPERTIES=") {
				return kv + "\n"
			}
		}
		t.Fatal("no CUSTOM_SERVER_PROPERTIES")
		return ""
	}
	if r := kid.postForm(base+"/start", nil); r.status != http.StatusSeeOther {
		t.Fatalf("start: %d", r.status)
	}
	if c := custom(); !strings.Contains(c, "\nresource-pack=\n") {
		t.Fatalf("a pack was sent without a file port: %q", c)
	}
	if r := parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("public_host", "play.example.net"); f.Set("files_port", "0") })); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	// Set the port in the store only: this test opens no real port.
	set, _ := e.store.Settings(ctx)
	set.FilesPort = 8123
	if _, err := e.store.SaveSettings(ctx, store.Actor{Name: "dana"}, set); err != nil {
		t.Fatal(err)
	}
	want := "http://play.example.net:8123/p/" + lib.PublicID + ".zip"
	if page := kid.get(base); !strings.Contains(page.body, want) {
		t.Fatal("the server page does not show the pack's link")
	}
	if r := kid.postForm(base+"/restart", nil); r.status != http.StatusSeeOther {
		t.Fatalf("restart: %d", r.status)
	}
	c := custom()
	for _, l := range []string{"resource-pack=" + want, "resource-pack-sha1=" + lib.SHA1, "require-resource-pack=true"} {
		if !strings.Contains(c, "\n"+l+"\n") {
			t.Errorf("no line %q in %q", l, c)
		}
	}
	if !strings.HasSuffix(c, "white-list=true\n") {
		t.Fatal("the locked keys are not last")
	}
	// No pack again.
	if r := kid.postForm(base+"/pack", url.Values{"pack_id": {"0"}}); r.status != http.StatusSeeOther {
		t.Fatalf("no pack: %d", r.status)
	}
	if sp, _ := e.store.ServerPack(ctx, sv[0].ID); sp != nil {
		t.Fatalf("server pack = %+v", sp)
	}
	if !strings.Contains(e.audit(), "server.pack") {
		t.Fatal("the pack choice is not in the audit log")
	}
}
