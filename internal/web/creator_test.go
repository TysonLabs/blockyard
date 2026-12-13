package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TysonLabs/blockyard/internal/pack"
	"github.com/TysonLabs/blockyard/internal/store"
	"github.com/TysonLabs/blockyard/internal/vanilla"
)

func solidPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func dataURL(b []byte) string { return dataURLPrefix + base64.StdEncoding.EncodeToString(b) }

const (
	stonePath = "assets/minecraft/textures/block/stone.png"
	applePath = "assets/minecraft/textures/item/apple.png"
	lavaPath  = "assets/minecraft/textures/block/lava_still.png"
)

var (
	grey = color.NRGBA{R: 120, G: 120, B: 120, A: 255}
	red  = color.NRGBA{R: 220, G: 20, B: 20, A: 255}
	blue = color.NRGBA{R: 20, G: 20, B: 220, A: 255}
)

// fakeGames stands in for Mojang: one version with three pictures.
type fakeGames struct {
	game *vanilla.Game
	down atomic.Bool
}

func newFakeGames(t *testing.T) *fakeGames {
	t.Helper()
	g, err := vanilla.NewGame("1.21.4", 46, map[string][]byte{
		stonePath: solidPNG(t, 16, 16, grey),
		applePath: solidPNG(t, 16, 16, color.NRGBA{}),
		lavaPath:  solidPNG(t, 16, 320, red),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &fakeGames{game: g}
}

func (f *fakeGames) Releases(context.Context, int) ([]string, error) {
	if f.down.Load() {
		return nil, vanilla.ErrDown
	}
	return []string{"1.21.4", "1.20.1"}, nil
}

func (f *fakeGames) Game(_ context.Context, version string) (*vanilla.Game, error) {
	switch {
	case f.down.Load():
		return nil, vanilla.ErrDown
	case version == "1.8":
		return nil, vanilla.ErrTooOld
	case version != "1.21.4":
		return nil, vanilla.ErrNoVersion
	}
	return f.game, nil
}

func TestCreator_PaintBuildAndUse(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	ctx := context.Background()

	if page := kid.get("/creator"); page.status != http.StatusOK || !strings.Contains(page.body, `<option value="1.21.4">`) || !strings.Contains(page.body, "No packs yet") {
		t.Fatalf("creator page: %d", page.status)
	}
	for name, c := range map[string]struct {
		form url.Values
		want int
	}{
		"no name":        {url.Values{"name": {" "}, "version": {"1.21.4"}}, http.StatusUnprocessableEntity},
		"no version":     {url.Values{"name": {"x"}}, http.StatusUnprocessableEntity},
		"odd version":    {url.Values{"name": {"x"}, "version": {"../1.21.4"}}, http.StatusUnprocessableEntity},
		"not a release":  {url.Values{"name": {"x"}, "version": {"9.9.9"}}, http.StatusUnprocessableEntity},
		"too old":        {url.Values{"name": {"x"}, "version": {"1.8"}}, http.StatusUnprocessableEntity},
		"very long name": {url.Values{"name": {strings.Repeat("n", 300)}, "version": {"1.21.4"}}, http.StatusUnprocessableEntity},
	} {
		if r := kid.postForm("/creator", c.form); r.status != c.want {
			t.Errorf("%s: %d", name, r.status)
		}
	}
	e.games.down.Store(true)
	if r := kid.postForm("/creator", url.Values{"name": {"x"}, "version": {"1.21.4"}}); r.status != http.StatusBadGateway || !strings.Contains(r.body, "could not be fetched from Mojang") {
		t.Fatalf("Mojang down: %d", r.status)
	}
	if page := kid.get("/creator"); page.status != http.StatusOK || !strings.Contains(page.body, "type the version") {
		t.Fatalf("creator page without the list: %d", page.status)
	}
	e.games.down.Store(false)
	if list, _ := e.store.ListProjects(ctx); len(list) != 0 {
		t.Fatalf("a refused form made %d projects", len(list))
	}

	r := kid.postForm("/creator", url.Values{"name": {"Kid's <pack>"}, "version": {"1.21.4"}})
	if r.status != http.StatusSeeOther || r.header.Get("Location") != "/creator/1" {
		t.Fatalf("create: %d %q", r.status, r.header.Get("Location"))
	}
	page := kid.get("/creator/1")
	if page.status != http.StatusOK || !strings.Contains(page.body, "Kid&#39;s &lt;pack&gt;") || !strings.Contains(page.body, `data-tile="stone"`) ||
		strings.Contains(page.body, "lava_still") || strings.Contains(page.body, `data-tile="apple"`) || !strings.Contains(page.body, "1 pictures of this kind are not shown") {
		t.Fatalf("project page: %d", page.status)
	}
	if page := kid.get("/creator/1?kind=item"); !strings.Contains(page.body, `data-tile="apple"`) || strings.Contains(page.body, `data-tile="stone"`) {
		t.Fatal("the item tab does not show items only")
	}
	texture := "/creator/1/texture?path=" + url.QueryEscape(stonePath)
	orig := kid.get(texture)
	if orig.status != http.StatusOK || orig.header.Get("Content-Type") != "image/png" || orig.body != string(solidPNG(t, 16, 16, grey)) {
		t.Fatalf("game's picture: %d %q", orig.status, orig.header.Get("Content-Type"))
	}
	for _, bad := range []string{"", lavaPath, "assets/minecraft/textures/block/nope.png", "assets/minecraft/textures/block/../block/stone.png", "pack.mcmeta", "/etc/passwd"} {
		q := "?path=" + url.QueryEscape(bad)
		if r := kid.get("/creator/1/texture" + q); r.status != http.StatusNotFound {
			t.Errorf("texture %q: %d", bad, r.status)
		}
		if r := kid.get("/creator/1/paint" + q); r.status != http.StatusNotFound {
			t.Errorf("paint page %q: %d", bad, r.status)
		}
		if r := kid.postForm("/creator/1/paint", url.Values{"path": {bad}, "png": {dataURL(solidPNG(t, 16, 16, red))}}); r.status != http.StatusNotFound {
			t.Errorf("paint %q: %d", bad, r.status)
		}
	}
	if page := kid.get("/creator/1/paint?path=" + url.QueryEscape(stonePath)); page.status != http.StatusOK || !strings.Contains(page.body, `data-w="16"`) || strings.Contains(page.body, "Remove my picture") {
		t.Fatalf("paint page: %d", page.status)
	}

	// Build with nothing painted.
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Paint at least one picture") {
		t.Fatalf("empty build: %d", r.status)
	}

	// What is not a picture of the right size is refused.
	for name, bad := range map[string]string{
		"nothing":        "",
		"not a data URL": base64.StdEncoding.EncodeToString(solidPNG(t, 16, 16, red)),
		"not base64":     dataURLPrefix + "@@@@",
		"not a png":      dataURL([]byte("<script>alert(1)</script>")),
		"wrong size":     dataURL(solidPNG(t, 24, 24, red)),
		"not square":     dataURL(solidPNG(t, 16, 32, red)),
		"too fine":       dataURL(solidPNG(t, 256, 256, red)),
		"svg":            "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg/>")),
	} {
		if r := kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {bad}}); r.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, r.status)
		}
	}
	if p, _ := e.store.ProjectByID(ctx, 1); p.Painted != 0 {
		t.Fatalf("a refused picture was saved: %d", p.Painted)
	}

	// The game's own picture, sent back, is not a painted picture.
	if r := kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {dataURL(solidPNG(t, 16, 16, grey))}}); r.status != http.StatusSeeOther {
		t.Fatalf("unchanged picture: %d", r.status)
	}
	if p, _ := e.store.ProjectByID(ctx, 1); p.Painted != 0 {
		t.Fatal("the game's own picture counts as painted")
	}

	// Paint. Bytes after the picture are not kept.
	sent := append(solidPNG(t, 16, 16, red), []byte("<script>alert(1)</script>")...)
	r = kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {dataURL(sent)}})
	if r.status != http.StatusSeeOther || r.header.Get("Location") != "/creator/1?kind=block#stone" {
		t.Fatalf("paint: %d %q", r.status, r.header.Get("Location"))
	}
	painted := kid.get(texture)
	if strings.Contains(painted.body, "script") || painted.body == orig.body {
		t.Fatal("the painted picture is not a clean new picture")
	}
	if img, err := png.Decode(strings.NewReader(painted.body)); err != nil || color.NRGBAModel.Convert(img.At(5, 5)) != red {
		t.Fatalf("painted picture: %v", err)
	}
	if again := kid.get(texture + "&orig=1"); again.body != orig.body {
		t.Fatal("orig=1 does not give the game's picture")
	}
	if page := kid.get("/creator/1"); !strings.Contains(page.body, "data-painted") || !strings.Contains(page.body, "&amp;v=") {
		t.Fatal("the tile is not marked as painted")
	}
	if page := kid.get("/creator/1/paint?path=" + url.QueryEscape(stonePath)); !strings.Contains(page.body, "Remove my picture") {
		t.Fatal("the paint page does not offer to remove the picture")
	}

	// Build: the pack is in the library at once, and is a real pack.
	if r := parent.postForm("/settings", settingsForm(nil)); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	if r := kid.postForm("/servers", serverFields("Survival", nil)); r.status != http.StatusSeeOther {
		t.Fatalf("server: %d", r.status)
	}
	r = kid.postForm("/creator/1/build", nil)
	if r.status != http.StatusSeeOther || r.header.Get("Location") != "/packs/1" {
		t.Fatalf("build: %d %q", r.status, r.header.Get("Location"))
	}
	built, _ := e.store.PackByID(ctx, 1)
	if built.Status != store.PackApproved || built.Source != "creator" || built.Name != "Kid's <pack>" || built.Format != 46 || built.Files != 2 {
		t.Fatalf("built pack = %+v", built)
	}
	file := filepath.Join(filepath.Dir(e.addonDir), "packs", built.SHA256+".zip")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pack.Check(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("built pack does not pass the check: %v", err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "pack.mcmeta,"+stonePath {
		t.Fatalf("pack holds %v", names)
	}
	if page := kid.get("/packs/1"); page.status != http.StatusOK || !strings.Contains(page.body, "In the library") {
		t.Fatalf("pack page: %d", page.status)
	}
	if r := kid.postForm("/servers/1/pack", url.Values{"pack_id": {"1"}}); r.status != http.StatusSeeOther {
		t.Fatalf("choose the built pack: %d", r.status)
	}

	// Nothing changed: no second pack.
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Nothing changed") {
		t.Fatalf("same build: %d", r.status)
	}
	if got := packFiles(t, e); len(got) != 1 {
		t.Fatalf("pack files after the same build: %v", got)
	}

	// Paint again and build: the server follows, the old file is gone.
	kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {dataURL(solidPNG(t, 16, 16, blue))}})
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusSeeOther || r.header.Get("Location") != "/packs/2" {
		t.Fatalf("second build: %d %q", r.status, r.header.Get("Location"))
	}
	second, _ := e.store.PackByID(ctx, 2)
	if got := packFiles(t, e); len(got) != 1 || got[0] != second.SHA256+".zip" {
		t.Fatalf("pack files after the second build: %v", got)
	}
	if sp, _ := e.store.ServerPack(ctx, 1); sp == nil || sp.Pack.ID != 2 {
		t.Fatalf("server's pack after the second build: %+v", sp)
	}
	// Back to the first picture: the same bytes as the build that was
	// taken out of the library by the second build. That is a new pack.
	kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "png": {dataURL(solidPNG(t, 16, 16, red))}})
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusSeeOther || r.header.Get("Location") != "/packs/3" {
		t.Fatalf("third build: %d %q", r.status, r.header.Get("Location"))
	}
	third, _ := e.store.PackByID(ctx, 3)
	if got := packFiles(t, e); third.SHA256 != built.SHA256 || len(got) != 1 || got[0] != built.SHA256+".zip" {
		t.Fatalf("pack files after the third build: %v", got)
	}
	if sp, _ := e.store.ServerPack(ctx, 1); sp == nil || sp.Pack.ID != 3 {
		t.Fatalf("server's pack after the third build: %+v", sp)
	}
	if !strings.Contains(e.audit(), "creator.build") {
		t.Fatal("the build is not in the audit log")
	}

	// Remove the picture; then nothing is painted and a build is refused.
	if r := kid.postForm("/creator/1/paint", url.Values{"path": {stonePath}, "reset": {"1"}}); r.status != http.StatusSeeOther {
		t.Fatalf("remove picture: %d", r.status)
	}
	if got := kid.get(texture); got.body != orig.body {
		t.Fatal("after removing, the game's picture is not back")
	}
	if r := kid.postForm("/creator/1/build", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("build after removing: %d", r.status)
	}

	// A parent sees and can use the creator too. Delete keeps the pack.
	if page := parent.get("/creator"); !strings.Contains(page.body, "Kid&#39;s &lt;pack&gt;") || !strings.Contains(page.body, `href="/packs/3"`) {
		t.Fatal("the parent does not see the kid's pack in the creator")
	}
	if r := parent.postForm("/creator/1/delete", nil); r.status != http.StatusSeeOther || r.header.Get("Location") != "/creator" {
		t.Fatalf("delete: %d", r.status)
	}
	for _, path := range []string{"/creator/1", "/creator/1/paint?path=" + url.QueryEscape(stonePath), texture, "/creator/99", "/creator/x"} {
		if r := kid.get(path); r.status != http.StatusNotFound {
			t.Errorf("%s after delete: %d", path, r.status)
		}
	}
	for _, path := range []string{"/creator/1/build", "/creator/1/delete", "/creator/1/paint"} {
		if r := kid.postForm(path, url.Values{"path": {stonePath}, "png": {dataURL(solidPNG(t, 16, 16, red))}}); r.status != http.StatusNotFound {
			t.Errorf("POST %s after delete: %d", path, r.status)
		}
	}
	if still, _ := e.store.PackByID(ctx, 3); still.Status != store.PackApproved {
		t.Fatalf("pack after project delete: %s", still.Status)
	}

	// Nobody who is not signed in gets a picture or a page.
	anon := e.browser()
	for _, path := range []string{"/creator", "/creator/1", texture} {
		if r := anon.get(path); r.status != http.StatusSeeOther {
			t.Errorf("anonymous %s: %d", path, r.status)
		}
	}
}
