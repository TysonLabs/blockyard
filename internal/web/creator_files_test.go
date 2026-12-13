package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/TysonLabs/blockyard/internal/pack"
	"github.com/TysonLabs/blockyard/internal/store"
)

type upFile struct {
	name string
	data []byte
}

// uploadPictures posts files to a project, as the forms do.
func (b *browser) uploadPictures(path string, fields map[string]string, files ...upFile) response {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("csrf_token", b.csrf())
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	for _, f := range files {
		fw, _ := mw.CreateFormFile("files", f.name)
		fw.Write(f.data)
	}
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, b.e.ts.URL+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return b.do(req)
}

func zipOf(t *testing.T, files ...upFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, _ := zw.Create(f.name)
		w.Write(f.data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCreator_PictureUploadLimits(t *testing.T) {
	files := make([]*multipart.FileHeader, maxUploadFiles)
	for i := range files {
		files[i] = &multipart.FileHeader{Size: int64(maxPictureUpload / maxUploadFiles)}
	}
	files[0].Size += maxPictureUpload % maxUploadFiles
	form := &multipart.Form{File: map[string][]*multipart.FileHeader{"files": files}}
	if got, ok := pictureUploadFiles(form); !ok || len(got) != maxUploadFiles {
		t.Fatal("an upload at the file-count and byte limits was refused")
	}

	form.File["ignored"] = []*multipart.FileHeader{{Size: 0}}
	if _, ok := pictureUploadFiles(form); ok {
		t.Fatal("a file part under another field bypassed the 300-file limit")
	}

	form = &multipart.Form{File: map[string][]*multipart.FileHeader{
		"files": {{Size: maxPictureUpload}, {Size: 1}},
	}}
	if _, ok := pictureUploadFiles(form); ok {
		t.Fatal("file payloads larger than 24 MiB were accepted")
	}

	if !zipPictureFits(store.MaxTextureBytes, maxUnzipped-store.MaxTextureBytes) {
		t.Fatal("a zip picture ending exactly at the unzipped limit was refused")
	}
	if zipPictureFits(store.MaxTextureBytes, maxUnzipped-store.MaxTextureBytes+1) {
		t.Fatal("a zip picture crossing the 96 MiB unzipped limit was accepted")
	}
	if !zipEntriesFit(3000, 3000) || zipEntriesFit(3000, 3001) {
		t.Fatal("the 6,000-entry limit was not applied across all zips in the upload")
	}
}

// Pictures made in another program: out as one PNG or one zip, back in as
// PNG files or a zip, through the same door as the painter's pictures.
func TestCreator_PicturesOutAndIn(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	ctx := context.Background()
	if r := kid.postForm("/creator", url.Values{"name": {"GIMP pack"}, "version": {"1.21.4"}}); r.status != http.StatusSeeOther {
		t.Fatalf("create: %d", r.status)
	}
	painted := func() int {
		p, err := e.store.ProjectByID(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		return p.Painted
	}
	stoneQ := url.QueryEscape(stonePath)

	// The guide is there for every signed-in person.
	if r := kid.get("/creator/guide"); r.status != http.StatusOK || !strings.Contains(r.body, "Export As") || !strings.Contains(r.body, "Why it works") {
		t.Fatalf("guide: %d", r.status)
	}
	if r := e.browser().get("/creator/guide"); r.status == http.StatusOK {
		t.Fatal("the guide is shown without a session")
	}

	// One picture out, under the game's name.
	r := kid.get("/creator/1/texture?dl=1&path=" + stoneQ)
	if r.status != http.StatusOK || r.header.Get("Content-Disposition") != `attachment; filename="stone.png"` || r.header.Get("Content-Type") != "image/png" {
		t.Fatalf("download: %d %q", r.status, r.header.Get("Content-Disposition"))
	}
	if w, h, err := pack.PNGSize([]byte(r.body)); err != nil || w != 16 || h != 16 {
		t.Fatalf("downloaded picture: %dx%d %v", w, h, err)
	}

	// One picture in, from its own page: the file's name does not matter,
	// and a finer picture is taken.
	if r := kid.uploadPictures("/creator/1/upload", map[string]string{"path": stonePath}, upFile{"anything at all.PNG", solidPNG(t, 32, 32, blue)}); r.status != http.StatusSeeOther {
		t.Fatalf("upload one: %d %s", r.status, r.body)
	}
	if painted() != 1 {
		t.Fatal("the uploaded picture was not kept")
	}
	if page := kid.get("/creator/1/paint?path=" + stoneQ); !strings.Contains(page.body, `data-w="32"`) || !strings.Contains(page.body, "Remove my picture") {
		t.Fatal("the painter does not open the finer picture at its size")
	}
	// The painter can save at that size too, and a file of the wrong
	// kind or size from the picture's page is refused with the reason.
	if r := kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {dataURL(solidPNG(t, 64, 64, red))}}); r.status != http.StatusSeeOther {
		t.Fatalf("painter save at 64: %d", r.status)
	}
	for name, f := range map[string]upFile{
		"wrong size": {"stone.png", solidPNG(t, 20, 20, red)},
		"not square": {"stone.png", solidPNG(t, 16, 32, red)},
		"not a png":  {"stone.png", []byte("<svg onload=alert(1)>")},
		"a zip":      {"stone.zip", zipOf(t, upFile{stonePath, solidPNG(t, 16, 16, red)})},
		"an xcf":     {"stone.xcf", []byte("gimp xcf file")},
	} {
		if r := kid.uploadPictures("/creator/1/upload", map[string]string{"path": stonePath}, f); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "That file was not used") {
			t.Errorf("%s from the picture's page: %d", name, r.status)
		}
	}
	if r := kid.uploadPictures("/creator/1/upload", map[string]string{"path": lavaPath}, upFile{"lava_still.png", solidPNG(t, 16, 16, red)}); r.status != http.StatusNotFound {
		t.Errorf("a picture the creator does not handle: %d", r.status)
	}
	if r := kid.uploadPictures("/creator/1/upload", nil); r.status != http.StatusUnprocessableEntity {
		t.Errorf("no file: %d", r.status)
	}

	// Several PNG files, by name, for the kind that is chosen.
	r = kid.uploadPictures("/creator/1/upload", map[string]string{"kind": "item"},
		upFile{"Apple.png", solidPNG(t, 16, 16, red)},
		upFile{"stone.png", solidPNG(t, 16, 16, red)}, // a block, not an item
		upFile{"notes.txt", []byte("hello")},
		upFile{"<i>odd.png", solidPNG(t, 16, 16, red)})
	if r.status != http.StatusOK || !strings.Contains(r.body, "1 picture is now yours") || !strings.Contains(r.body, "the game has no item picture with this name") ||
		!strings.Contains(r.body, "not a PNG file or a zip") || strings.Contains(r.body, "<i>odd") || !strings.Contains(r.body, "&lt;i&gt;odd.png") {
		t.Fatalf("upload several: %d", r.status)
	}
	if painted() != 2 {
		t.Fatalf("painted = %d, want stone and apple", painted())
	}

	// Everything out as one zip: the person's pictures where there are
	// some, the game's elsewhere, in a pack's folders, with the steps.
	r = kid.get("/creator/1/export")
	if r.status != http.StatusOK || r.header.Get("Content-Type") != "application/zip" || !strings.Contains(r.header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %d", r.status)
	}
	zr, err := zip.NewReader(strings.NewReader(r.body), int64(len(r.body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		got[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	if len(got) != 3 || !strings.Contains(string(got["READ ME.txt"]), "Export As") || got[lavaPath] != nil {
		t.Fatalf("export holds %d files", len(got))
	}
	if w, _, _ := pack.PNGSize(got[stonePath]); w != 64 {
		t.Fatalf("exported stone is %d wide, want the person's 64", w)
	}

	// The whole folder back as a zip, as a Mac zips it: a folder name in
	// front and hidden files. Unchanged pictures are left alone; a
	// picture that is the game's own again stops being the person's.
	back := zipOf(t,
		upFile{"my pack/READ ME.txt", got["READ ME.txt"]},
		upFile{"my pack/" + stonePath, solidPNG(t, 16, 16, grey)}, // the game's own again
		upFile{"my pack/" + applePath, solidPNG(t, 128, 128, blue)},
		upFile{"__MACOSX/my pack/" + applePath, []byte("resource fork")},
		upFile{"my pack/assets/minecraft/textures/block/.DS_Store.png", []byte("x")},
		upFile{"my pack/" + lavaPath, solidPNG(t, 16, 320, red)},
		upFile{"my pack/assets/minecraft/textures/block/unknown_block.png", solidPNG(t, 16, 16, red)},
		upFile{"my pack/../../etc/passwd.png", solidPNG(t, 16, 16, red)})
	r = kid.uploadPictures("/creator/1/upload", map[string]string{"kind": "block"}, upFile{"my pack.zip", back})
	if r.status != http.StatusOK || !strings.Contains(r.body, "1 picture is now yours") || !strings.Contains(r.body, "1 was not changed") ||
		!strings.Contains(r.body, "lava_still.png") || !strings.Contains(r.body, "unknown_block.png") || !strings.Contains(r.body, "passwd.png") {
		t.Fatalf("upload zip: %d", r.status)
	}
	if painted() != 1 {
		t.Fatalf("painted after the zip = %d, want only the apple", painted())
	}
	apple, err := e.store.Texture(ctx, 1, applePath)
	if err != nil {
		t.Fatal(err)
	}
	if w, _, _ := pack.PNGSize(apple); w != 128 {
		t.Fatalf("apple is %d wide", w)
	}
	// The same zip again: nothing is new.
	if r = kid.uploadPictures("/creator/1/upload", nil, upFile{"my pack.zip", back}); !strings.Contains(r.body, "0 pictures are now yours") || !strings.Contains(r.body, "2 were not changed") {
		t.Fatalf("the same zip again: %d", r.status)
	}
	// Just "block/stone.png" in a zip is understood too.
	r = kid.uploadPictures("/creator/1/upload", nil, upFile{"few.zip", zipOf(t, upFile{"block/stone.png", solidPNG(t, 16, 16, blue)})})
	if r.status != http.StatusOK || painted() != 2 {
		t.Fatalf("short paths in a zip: %d, painted %d", r.status, painted())
	}

	// A finer picture builds into a pack that passes the pack check.
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusSeeOther {
		t.Fatalf("build: %d %s", r.status, r.body)
	}
	// What is not a zip, and a zip with too much in it.
	if r := kid.uploadPictures("/creator/1/upload", nil, upFile{"broken.zip", []byte("PK not really")}); r.status != http.StatusOK || !strings.Contains(r.body, "not a zip file") {
		t.Fatalf("broken zip: %d", r.status)
	}
	var many []upFile
	for i := 0; i < maxUploadFiles+1; i++ {
		many = append(many, upFile{"stone.png", []byte("x")})
	}
	if r := kid.uploadPictures("/creator/1/upload", nil, many...); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("too many files: %d", r.status)
	}
	// Without the form's token nothing is taken.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "stone.png")
	fw.Write(solidPNG(t, 16, 16, red))
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/creator/1/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if r := kid.do(req); r.status != http.StatusForbidden {
		t.Fatalf("upload without a token: %d", r.status)
	}
}
