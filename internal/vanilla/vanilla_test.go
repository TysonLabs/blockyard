package vanilla

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jarOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, _ := zw.Create(name)
		w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// mojang is a stand-in for Mojang's two download hosts.
type mojang struct {
	ts       *httptest.Server
	jars     map[string][]byte // version -> game file
	lieSHA   map[string]bool   // the version file names a wrong checksum
	lieMeta  map[string]bool   // the list names a wrong checksum for the version file
	redirect map[string]bool
	down     atomic.Bool
	hits     atomic.Int64
}

func newMojang(t *testing.T) *mojang {
	m := &mojang{jars: map[string][]byte{}, lieSHA: map[string]bool{}, lieMeta: map[string]bool{}, redirect: map[string]bool{}}
	m.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.hits.Add(1)
		if m.down.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/manifest":
			type ver struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				URL  string `json:"url"`
				SHA1 string `json:"sha1"`
			}
			list := []ver{{ID: "25w01a", Type: "snapshot", URL: m.ts.URL + "/v/25w01a", SHA1: strings.Repeat("0", 40)}}
			for _, id := range []string{"1.21.4", "1.21.3", "1.8", "0.9"} {
				sum := sha1Hex(m.versionFile(id))
				if m.lieMeta[id] {
					sum = strings.Repeat("1", 40)
				}
				list = append(list, ver{ID: id, Type: "release", URL: m.ts.URL + "/v/" + id, SHA1: sum})
			}
			list = append(list, ver{ID: "../evil", Type: "release", URL: m.ts.URL + "/v/x", SHA1: strings.Repeat("0", 40)})
			json.NewEncoder(w).Encode(map[string]any{"versions": list})
		case len(parts) == 2 && parts[0] == "v":
			w.Write(m.versionFile(parts[1]))
		case len(parts) == 2 && parts[0] == "jar":
			if m.redirect[parts[1]] {
				http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
				return
			}
			w.Write(m.jars[parts[1]])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.ts.Close)
	return m
}

func (m *mojang) versionFile(id string) []byte {
	jar := m.jars[id]
	sum := sha1Hex(jar)
	if m.lieSHA[id] {
		sum = strings.Repeat("2", 40)
	}
	out, _ := json.Marshal(map[string]any{"downloads": map[string]any{"client": map[string]any{"sha1": sum, "size": len(jar), "url": m.ts.URL + "/jar/" + id}}})
	return out
}

func (m *mojang) client(t *testing.T, dir string) *Client {
	c := New(dir)
	c.manifestURL = m.ts.URL + "/manifest"
	host := strings.TrimPrefix(m.ts.URL, "http://")
	c.checkHost = func(u *url.URL, _ string) bool { return u.Host == host }
	return c
}

func TestGame_FetchCheckAndRead(t *testing.T) {
	ctx := context.Background()
	m := newMojang(t)
	stone := pngOf(t, 16, 16)
	m.jars["1.21.4"] = jarOf(t, map[string][]byte{
		"version.json": []byte(`{"id":"1.21.4","pack_version":{"resource":46,"data":61}}`),
		"assets/minecraft/textures/block/stone.png":        stone,
		"assets/minecraft/textures/block/lava_still.png":   pngOf(t, 16, 320),
		"assets/minecraft/textures/item/apple.png":         pngOf(t, 16, 16),
		"assets/minecraft/textures/entity/pig.png":         pngOf(t, 64, 32),
		"assets/minecraft/textures/block/broken.png":       []byte("not a picture"),
		"assets/minecraft/textures/block/UPPER.png":        stone,
		"assets/minecraft/textures/block/sub/deep.png":     stone,
		"assets/minecraft/textures/block/stone.png.mcmeta": []byte("{}"),
		"net/minecraft/Main.class":                         []byte("code"),
	})
	m.jars["1.21.3"] = jarOf(t, map[string][]byte{
		"version.json": []byte(`{"pack_version":{"resource_major":69,"resource_minor":0}}`),
		"assets/minecraft/textures/item/apple.png": stone,
	})
	m.jars["1.8"] = jarOf(t, map[string][]byte{"assets/minecraft/textures/blocks/stone.png": stone})
	dir := filepath.Join(t.TempDir(), "vanilla")
	c := m.client(t, dir)

	rel, err := c.Releases(ctx, 3)
	if err != nil || strings.Join(rel, ",") != "1.21.4,1.21.3,1.8" {
		t.Fatalf("releases = %v, %v", rel, err)
	}
	g, err := c.Game(ctx, "1.21.4")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tx := range g.Textures {
		names = append(names, tx.Kind+"/"+tx.Name)
	}
	if g.Format != 46 || strings.Join(names, ",") != "block/lava_still,block/stone,item/apple" {
		t.Fatalf("game = format %d, %v", g.Format, names)
	}
	if tx, ok := g.Find("assets/minecraft/textures/block/lava_still.png"); !ok || tx.W != 16 || tx.H != 320 {
		t.Fatalf("lava = %+v", tx)
	}
	if got, err := g.Read("assets/minecraft/textures/block/stone.png"); err != nil || !bytes.Equal(got, stone) {
		t.Fatalf("read stone: %v", err)
	}
	if _, err := g.Read("net/minecraft/Main.class"); !errors.Is(err, ErrNoTexture) {
		t.Fatalf("read code: %v", err)
	}

	// The second call, and a new client after a restart, fetch nothing.
	before := m.hits.Load()
	if again, _ := c.Game(ctx, "1.21.4"); again != g {
		t.Fatal("the game was opened twice")
	}
	m.down.Store(true)
	if g2, err := m.client(t, dir).Game(ctx, "1.21.4"); err != nil || len(g2.Textures) != 3 {
		t.Fatalf("after a restart without Mojang: %v", err)
	}
	if m.hits.Load() != before {
		t.Fatal("a kept game file was fetched again")
	}
	m.down.Store(false)

	if g, err := c.Game(ctx, "1.21.3"); err != nil || g.Format != 69 {
		t.Fatalf("newer version file: %+v, %v", g, err)
	}

	// Too old: said once, not fetched again, and the file is not kept.
	if _, err := c.Game(ctx, "1.8"); !errors.Is(err, ErrTooOld) {
		t.Fatalf("1.8: %v", err)
	}
	before = m.hits.Load()
	if _, err := c.Game(ctx, "1.8"); !errors.Is(err, ErrTooOld) || m.hits.Load() != before {
		t.Fatalf("1.8 again: %v, fetched again: %v", err, m.hits.Load() != before)
	}
	if _, err := os.Stat(filepath.Join(dir, "1.8.jar")); !os.IsNotExist(err) {
		t.Fatal("the unusable game file was kept")
	}

	for _, bad := range []string{"", "9.9.9", "25w01a", "../evil", "1.21.4/../x", "latest"} {
		if _, err := c.Game(ctx, bad); !errors.Is(err, ErrNoVersion) {
			t.Errorf("version %q: %v", bad, err)
		}
	}
}

func TestGame_RefusesWhatMojangDidNotPromise(t *testing.T) {
	ctx := context.Background()
	jar := func(t *testing.T) []byte {
		return jarOf(t, map[string][]byte{"version.json": []byte(`{"pack_version":{"resource":46}}`), "assets/minecraft/textures/block/stone.png": pngOf(t, 16, 16)})
	}
	for name, breakIt := range map[string]func(m *mojang){
		"game file checksum":    func(m *mojang) { m.lieSHA["1.21.4"] = true },
		"version file checksum": func(m *mojang) { m.lieMeta["1.21.4"] = true },
	} {
		m := newMojang(t)
		m.jars["1.21.4"] = jar(t)
		breakIt(m)
		dir := t.TempDir()
		if _, err := m.client(t, dir).Game(ctx, "1.21.4"); !errors.Is(err, ErrBadFile) {
			t.Errorf("%s: %v", name, err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s: a file was kept: %v", name, left[0].Name())
		}
	}

	// A redirect is not followed.
	m := newMojang(t)
	m.jars["1.21.4"] = jar(t)
	m.redirect["1.21.4"] = true
	if _, err := m.client(t, t.TempDir()).Game(ctx, "1.21.4"); !errors.Is(err, ErrDown) {
		t.Fatalf("redirect: %v", err)
	}

	// Mojang is down and nothing is kept: the person is told, nothing breaks.
	m = newMojang(t)
	m.down.Store(true)
	c := m.client(t, t.TempDir())
	if _, err := c.Releases(ctx, 5); !errors.Is(err, ErrDown) {
		t.Fatalf("list while down: %v", err)
	}
	if _, err := c.Game(ctx, "1.21.4"); !errors.Is(err, ErrDown) {
		t.Fatalf("game while down: %v", err)
	}

	// The real client talks to Mojang's two hosts over https and to nothing
	// else: a link in Mojang's list that points elsewhere is not opened.
	real := New(t.TempDir())
	for _, link := range []string{m.ts.URL + "/manifest", "http://piston-meta.mojang.com/x", "https://piston-meta.mojang.com.evil.example/x", "https://user@evil.example/x", "file:///etc/passwd"} {
		before := m.hits.Load()
		if _, err := real.get(ctx, link, metaHost, 100); !errors.Is(err, ErrBadFile) || m.hits.Load() != before {
			t.Errorf("link %q: %v", link, err)
		}
	}
}

func TestPackFormat(t *testing.T) {
	for in, want := range map[string]int{
		`{"pack_version":5}`:                                        5,
		`{"pack_version":{"resource":46,"data":61}}`:                46,
		`{"pack_version":{"resource_major":69,"resource_minor":0}}`: 69,
		`{"pack_version":"x"}`:                                      0,
		`{"pack_version":{"resource":-1}}`:                          -1,
		`{}`:                                                        0,
		`not json`:                                                  0,
	} {
		if got := packFormat([]byte(in)); got != want {
			t.Errorf("%s: %d, want %d", in, got, want)
		}
	}
}

func TestValidNames(t *testing.T) {
	for _, ok := range []string{"1.21.4", "1.21", "26.4", "26.1.2"} {
		if !ValidVersion(ok) {
			t.Errorf("version %q refused", ok)
		}
	}
	for _, bad := range []string{"", "1", "1.", "a.b", "1.21.4.5", "1.21.4-rc1", "../1.21", "1.21\n"} {
		if ValidVersion(bad) {
			t.Errorf("version %q accepted", bad)
		}
	}
	for _, bad := range []string{"", "assets/minecraft/textures/block/../item/a.png", "assets/minecraft/textures/entity/pig.png", "assets/minecraft/textures/block/a.PNG",
		"assets/minecraft/textures/block/a/b.png", "/assets/minecraft/textures/block/a.png", "assets/minecraft/textures/block/a.png\n", "assets/other/textures/block/a.png"} {
		if ValidTexture(bad) {
			t.Errorf("texture %q accepted", bad)
		}
	}
	if !ValidTexture("assets/minecraft/textures/item/diamond_sword.png") {
		t.Error("a sword was refused")
	}
}
