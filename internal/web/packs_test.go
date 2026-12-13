package web

import (
	"archive/zip"
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TysonLabs/blockyard/internal/store"
)

func packZip(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i+1 < len(files); i += 2 {
		w, _ := zw.Create(files[i])
		w.Write([]byte(files[i+1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// upload posts a multipart form with one file. token "" leaves the CSRF
// field out.
func (b *browser) upload(path, token, name, filename string, data []byte) response {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if token != "" {
		mw.WriteField("csrf_token", token)
	}
	mw.WriteField("name", name)
	fw, _ := mw.CreateFormFile("pack", filename)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, b.e.ts.URL+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return b.do(req)
}

const goodMeta = `{"pack":{"pack_format":46,"description":"<b>bold</b> pack"}}`

func packFiles(t *testing.T, e *env) []string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(e.addonDir), "packs")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	return names
}

func TestPacks_ImportApproveLookRetire(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	ctx := context.Background()
	data := packZip(t, "pack.mcmeta", goodMeta, "assets/minecraft/textures/block/stone.png", "\x89PNG fake", "assets/minecraft/sounds/a.ogg", "OggS",
		"assets/minecraft/lang/en_us.json", `{"a":"<script>alert(1)</script>"}`)

	// No session, no token, wrong token: nothing is stored.
	anon := e.browser()
	if r := anon.upload("/packs", "x", "P", "p.zip", data); r.status != http.StatusUnauthorized {
		t.Fatalf("upload without a session: %d", r.status)
	}
	if r := kid.upload("/packs", "", "P", "p.zip", data); r.status != http.StatusForbidden {
		t.Fatalf("upload without a token: %d", r.status)
	}
	if r := kid.upload("/packs", parent.csrf(), "P", "p.zip", data); r.status != http.StatusForbidden {
		t.Fatalf("upload with another session's token: %d", r.status)
	}
	if got := packFiles(t, e); len(got) != 0 {
		t.Fatalf("refused uploads left files: %v", got)
	}

	// Files that are no pack are refused with the reason, and leave nothing.
	for want, bad := range map[string][]byte{
		"not a zip file":                  []byte("hello"),
		"no pack.mcmeta":                  packZip(t, "assets/a.png", "x"),
		"does not use: &#34;assets/x.exe": packZip(t, "pack.mcmeta", goodMeta, "assets/x.exe", "MZ"),
	} {
		r := kid.upload("/packs", kid.csrf(), "Bad", "bad.zip", bad)
		if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, want) {
			t.Errorf("%s: %d", want, r.status)
		}
	}
	if got := packFiles(t, e); len(got) != 0 {
		t.Fatalf("refused packs left files: %v", got)
	}

	// The kid's import waits.
	r := kid.upload("/packs", kid.csrf(), "", `C:\Users\kid\My <i>Pack.zip`, data)
	if r.status != http.StatusSeeOther || r.location != "/packs/1" {
		t.Fatalf("import: %d %s %s", r.status, r.location, r.body)
	}
	p, err := e.store.PackByID(ctx, 1)
	if err != nil || p.Status != store.PackPending || p.Name != "My <i>Pack" || p.Files != 4 || p.Format != 46 {
		t.Fatalf("pack = %+v, %v", p, err)
	}
	if got := packFiles(t, e); len(got) != 1 || got[0] != p.SHA256+".zip" {
		t.Fatalf("pack folder = %v", got)
	}
	if r := kid.upload("/packs", kid.csrf(), "Again", "again.zip", data); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "already in the library or waiting") {
		t.Fatalf("same file again: %d", r.status)
	}
	if got := packFiles(t, e); len(got) != 1 {
		t.Fatalf("a refused duplicate removed or added a file: %v", got)
	}

	// The page shows what is inside, escaped.
	page := kid.get("/packs/1")
	if page.status != http.StatusOK || !strings.Contains(page.body, "My &lt;i&gt;Pack") || !strings.Contains(page.body, "&lt;b&gt;bold&lt;/b&gt; pack") ||
		strings.Contains(page.body, "<b>bold") || !strings.Contains(page.body, "Waits for a parent") {
		t.Fatalf("pack page: %d", page.status)
	}
	if !strings.Contains(page.body, `src="/packs/1/file?name=assets%2fminecraft%2ftextures%2fblock%2fstone.png"`) || !strings.Contains(page.body, "en_us.json") {
		t.Fatal("the pack page does not list the pictures and files")
	}
	img := kid.get("/packs/1/file?name=assets/minecraft/textures/block/stone.png")
	if img.status != http.StatusOK || img.header.Get("Content-Type") != "image/png" || img.body != "\x89PNG fake" ||
		img.header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(img.header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("picture: %d %v", img.status, img.header)
	}
	// Text files of a pack are listed, never served.
	for _, name := range []string{"assets/minecraft/lang/en_us.json", "pack.mcmeta", "../x", "nope.png", ""} {
		if r := kid.get("/packs/1/file?name=" + name); r.status != http.StatusNotFound {
			t.Errorf("file %q: %d", name, r.status)
		}
	}
	if r := anon.get("/packs/1/file?name=assets/minecraft/textures/block/stone.png"); r.status == http.StatusOK {
		t.Fatal("a picture was served without a session")
	}
	dl := kid.get("/packs/1/download")
	if dl.status != http.StatusOK || dl.body != string(data) || !strings.HasPrefix(dl.header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d", dl.status)
	}

	// Only a parent decides.
	if r := kid.postForm("/library/packs/1/approve", nil); r.status != http.StatusForbidden {
		t.Fatalf("kid approves: %d", r.status)
	}
	if r := parent.postForm("/library/packs/1/approve", nil); r.status != http.StatusSeeOther {
		t.Fatalf("parent approves: %d", r.status)
	}
	if r := parent.postForm("/library/packs/1/decline", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("decline after approve: %d", r.status)
	}
	if list := kid.get("/packs"); !strings.Contains(list.body, "In the library") || !strings.Contains(list.body, `href="/packs/1"`) {
		t.Fatal("the approved pack is not in the library list")
	}

	// A parent's own import is in the library at once.
	other := packZip(t, "pack.mcmeta", goodMeta, "assets/b.png", "y")
	if r := parent.upload("/packs", parent.csrf(), "Parent pack", "pp.zip", other); r.status != http.StatusSeeOther {
		t.Fatalf("parent import: %d", r.status)
	}
	if p2, _ := e.store.PackByID(ctx, 2); p2.Status != store.PackApproved {
		t.Fatalf("parent pack = %+v", p2)
	}

	// Taking a pack out deletes its file and nothing else.
	if r := parent.postForm("/library/packs/1/retire", nil); r.status != http.StatusSeeOther {
		t.Fatalf("retire: %d", r.status)
	}
	if got := packFiles(t, e); len(got) != 1 || got[0] == p.SHA256+".zip" {
		t.Fatalf("pack folder after retire = %v", got)
	}
	if r := kid.get("/packs/1/download"); r.status != http.StatusNotFound {
		t.Fatalf("download of a retired pack: %d", r.status)
	}
	if r := kid.get("/packs/1"); r.status != http.StatusOK || !strings.Contains(r.body, "not kept any more") {
		t.Fatalf("page of a retired pack: %d", r.status)
	}
	// A declined pack's file goes too.
	third := packZip(t, "pack.mcmeta", goodMeta, "assets/c.png", "z")
	kid.upload("/packs", kid.csrf(), "Third", "t.zip", third)
	if r := parent.postForm("/library/packs/3/decline", nil); r.status != http.StatusSeeOther {
		t.Fatalf("decline: %d", r.status)
	}
	if got := packFiles(t, e); len(got) != 1 {
		t.Fatalf("pack folder after decline = %v", got)
	}
	audit := e.audit()
	for _, a := range []string{"pack.import", "pack.approve", "pack.retire", "pack.decline"} {
		if !strings.Contains(audit, a) {
			t.Errorf("audit has no %s", a)
		}
	}
}
