// Package vanilla gets the game's own textures, which the pack creator
// shows and paints over. They are Mojang's, so they are never part of
// Blockyard: the host fetches the official game file for one Minecraft
// version from Mojang's download servers, checks it against the checksum
// Mojang publishes, and reads textures out of it.
package vanilla

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The only two hosts this package talks to.
const (
	ManifestURL = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"
	metaHost    = "piston-meta.mojang.com"
	dataHost    = "piston-data.mojang.com"
)

// Limits.
const (
	maxManifestBytes = 4 << 20
	maxVersionBytes  = 2 << 20
	// MaxJarBytes is the largest game file that is kept. They are about
	// 30 to 45 MB.
	MaxJarBytes = 150 << 20
	// MaxTextureBytes is the largest texture that is read.
	MaxTextureBytes = 1 << 20
	manifestAge     = 6 * time.Hour
)

// Refusals.
var (
	ErrNoVersion = errors.New("that is not a Minecraft release")
	ErrTooOld    = errors.New("that Minecraft version is too old for the pack creator")
	ErrDown      = errors.New("the game's files could not be fetched from Mojang right now")
	ErrBadFile   = errors.New("the file from Mojang is not the one that was promised")
	ErrNoTexture = errors.New("the game has no such texture")
)

var (
	versionRE = regexp.MustCompile(`^[0-9]{1,2}(\.[0-9]{1,3}){1,2}$`)
	sha1RE    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// A texture the creator offers: one block or item picture.
	textureRE = regexp.MustCompile(`^assets/minecraft/textures/(block|item)/[a-z0-9_]{1,80}\.png$`)
)

// ValidVersion reports whether s looks like a release number.
func ValidVersion(s string) bool { return versionRE.MatchString(s) }

// ValidTexture reports whether path can be a texture the creator offers.
func ValidTexture(path string) bool { return textureRE.MatchString(path) }

// Texture is one picture of the game.
type Texture struct {
	Path string // assets/minecraft/textures/block/stone.png
	Kind string // block or item
	Name string // stone
	W, H int
}

// Game is one Minecraft version's file, opened.
type Game struct {
	Version string
	// Format is the resource pack format of that version.
	Format   int
	Textures []Texture
	byPath   map[string]int
	// data holds the pictures: about 1,700 small files, a few megabytes.
	data map[string][]byte
}

// Client fetches and keeps game files.
type Client struct {
	dir string
	hc  *http.Client
	// manifestURL is ManifestURL outside tests.
	manifestURL string
	checkHost   func(u *url.URL, want string) bool

	mu       sync.Mutex
	releases map[string]release
	order    []string
	fetched  time.Time
	games    map[string]*Game
	// tooOld remembers versions whose game file has no pictures the
	// creator can use, so they are not fetched again and again.
	tooOld map[string]bool
	// fetching holds one lock a version, so two people who pick the same
	// version cause one download.
	fetching map[string]*sync.Mutex
	now      func() time.Time
}

type release struct{ url, sha1 string }

// New returns a client that keeps game files in dir.
func New(dir string) *Client {
	c := &Client{dir: dir, manifestURL: ManifestURL, games: map[string]*Game{}, tooOld: map[string]bool{}, fetching: map[string]*sync.Mutex{}, now: time.Now}
	c.checkHost = func(u *url.URL, want string) bool { return u.Scheme == "https" && u.Host == want }
	c.hc = &http.Client{
		Timeout: 10 * time.Minute,
		// Mojang's links are direct. A redirect would lead somewhere that
		// was not checked.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

func (c *Client) get(ctx context.Context, rawURL, host string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !c.checkHost(u, host) {
		return nil, fmt.Errorf("%w: link %q is not on %s", ErrBadFile, rawURL, host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "blockyard")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDown, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrDown, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDown, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrBadFile, limit)
	}
	return data, nil
}

// loadReleases reads Mojang's list of versions, at most every few hours.
func (c *Client) loadReleases(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.releases != nil && c.now().Sub(c.fetched) < manifestAge
	c.mu.Unlock()
	if fresh {
		return nil
	}
	data, err := c.get(ctx, c.manifestURL, metaHost, maxManifestBytes)
	if err != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.releases != nil {
			return nil // an older list is better than none
		}
		return err
	}
	var doc struct {
		Versions []struct {
			ID, Type, URL, SHA1 string
		} `json:"versions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%w: version list: %v", ErrBadFile, err)
	}
	rel := map[string]release{}
	var order []string
	for _, v := range doc.Versions {
		if v.Type != "release" || !versionRE.MatchString(v.ID) || !sha1RE.MatchString(v.SHA1) {
			continue
		}
		if _, twice := rel[v.ID]; twice {
			continue
		}
		rel[v.ID] = release{url: v.URL, sha1: v.SHA1}
		order = append(order, v.ID)
	}
	if len(rel) == 0 {
		return fmt.Errorf("%w: the version list is empty", ErrBadFile)
	}
	c.mu.Lock()
	c.releases, c.order, c.fetched = rel, order, c.now()
	c.mu.Unlock()
	return nil
}

// Releases returns Minecraft's release numbers, newest first, at most max.
func (c *Client) Releases(ctx context.Context, max int) ([]string, error) {
	if err := c.loadReleases(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.order
	if len(out) > max {
		out = out[:max]
	}
	return append([]string(nil), out...), nil
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

// jarPath is where a version's game file is kept. version is checked.
func (c *Client) jarPath(version string) string { return filepath.Join(c.dir, version+".jar") }

// Game returns the opened game file of a version. The first call for a
// version downloads it, which takes a while; later calls are quick.
func (c *Client) Game(ctx context.Context, version string) (*Game, error) {
	if !versionRE.MatchString(version) {
		return nil, ErrNoVersion
	}
	c.mu.Lock()
	if g := c.games[version]; g != nil {
		c.mu.Unlock()
		return g, nil
	}
	lock := c.fetching[version]
	if lock == nil {
		lock = &sync.Mutex{}
		c.fetching[version] = lock
	}
	c.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	c.mu.Lock()
	g, old := c.games[version], c.tooOld[version]
	c.mu.Unlock()
	switch {
	case g != nil:
		return g, nil
	case old:
		return nil, ErrTooOld
	}

	path := c.jarPath(version)
	if _, err := os.Stat(path); err != nil {
		if err := c.fetch(ctx, version, path); err != nil {
			return nil, err
		}
	}
	g, err := open(version, path)
	if err != nil {
		// A file that cannot be used is not kept.
		os.Remove(path)
		if errors.Is(err, ErrTooOld) {
			c.mu.Lock()
			c.tooOld[version] = true
			c.mu.Unlock()
		}
		return nil, err
	}
	c.mu.Lock()
	c.games[version] = g
	c.mu.Unlock()
	return g, nil
}

// fetch downloads a version's game file to path, checked against the
// checksums Mojang publishes for it.
func (c *Client) fetch(ctx context.Context, version, path string) error {
	if err := c.loadReleases(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	rel, ok := c.releases[version]
	c.mu.Unlock()
	if !ok {
		return ErrNoVersion
	}
	meta, err := c.get(ctx, rel.url, metaHost, maxVersionBytes)
	if err != nil {
		return err
	}
	if sha1Hex(meta) != rel.sha1 {
		return fmt.Errorf("%w: version file checksum", ErrBadFile)
	}
	var doc struct {
		Downloads struct {
			Client struct {
				SHA1 string `json:"sha1"`
				Size int64  `json:"size"`
				URL  string `json:"url"`
			} `json:"client"`
		} `json:"downloads"`
	}
	if err := json.Unmarshal(meta, &doc); err != nil {
		return fmt.Errorf("%w: version file: %v", ErrBadFile, err)
	}
	cl := doc.Downloads.Client
	if !sha1RE.MatchString(cl.SHA1) || cl.Size <= 0 || cl.Size > MaxJarBytes {
		return fmt.Errorf("%w: game file facts", ErrBadFile)
	}
	jar, err := c.get(ctx, cl.URL, dataHost, cl.Size)
	if err != nil {
		return err
	}
	if int64(len(jar)) != cl.Size || sha1Hex(jar) != cl.SHA1 {
		return fmt.Errorf("%w: game file checksum", ErrBadFile)
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.dir, "game-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(jar); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("entry is larger than the limit")
	}
	return data, nil
}

// packFormat reads the resource pack format out of a game file's
// version.json. Mojang wrote it three ways: a number (1.14 to 1.16),
// {"resource": 46}, and {"resource_major": 69, "resource_minor": 0}.
func packFormat(versionJSON []byte) int {
	var doc struct {
		Pack json.RawMessage `json:"pack_version"`
	}
	if json.Unmarshal(versionJSON, &doc) != nil {
		return 0
	}
	var n int
	if json.Unmarshal(doc.Pack, &n) == nil {
		return n
	}
	var pv struct {
		Resource      int `json:"resource"`
		ResourceMajor int `json:"resource_major"`
	}
	if json.Unmarshal(doc.Pack, &pv) != nil {
		return 0
	}
	if pv.Resource != 0 {
		return pv.Resource
	}
	return pv.ResourceMajor
}

// open reads a game file's version facts and its list of textures.
func open(version, path string) (*Game, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadFile, err)
	}
	defer zr.Close()
	g := &Game{Version: version, byPath: map[string]int{}, data: map[string][]byte{}}
	for _, f := range zr.File {
		switch {
		case f.Name == "version.json":
			raw, err := readEntry(f, 64<<10)
			if err != nil {
				return nil, fmt.Errorf("%w: version.json", ErrBadFile)
			}
			g.Format = packFormat(raw)
		case textureRE.MatchString(f.Name) && f.UncompressedSize64 <= MaxTextureBytes:
			data, err := readEntry(f, MaxTextureBytes)
			if err != nil {
				continue
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				continue
			}
			m := textureRE.FindStringSubmatch(f.Name)
			g.data[f.Name] = data
			g.Textures = append(g.Textures, Texture{Path: f.Name, Kind: m[1], Name: strings.TrimSuffix(filepath.Base(f.Name), ".png"), W: cfg.Width, H: cfg.Height})
		}
	}
	if g.Format <= 0 || len(g.Textures) == 0 {
		return nil, ErrTooOld
	}
	sort.Slice(g.Textures, func(i, j int) bool { return g.Textures[i].Path < g.Textures[j].Path })
	for i, t := range g.Textures {
		g.byPath[t.Path] = i
	}
	return g, nil
}

// Find returns the texture at path.
func (g *Game) Find(path string) (Texture, bool) {
	i, ok := g.byPath[path]
	if !ok {
		return Texture{}, false
	}
	return g.Textures[i], true
}

// Read returns the picture at path, as the game ships it.
func (g *Game) Read(path string) ([]byte, error) {
	data, ok := g.data[path]
	if !ok {
		return nil, ErrNoTexture
	}
	return data, nil
}

// NewGame makes a Game from pictures that are already at hand. Tests use
// it in place of a download.
func NewGame(version string, format int, pictures map[string][]byte) (*Game, error) {
	g := &Game{Version: version, Format: format, byPath: map[string]int{}, data: map[string][]byte{}}
	for path, data := range pictures {
		m := textureRE.FindStringSubmatch(path)
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if m == nil || err != nil {
			return nil, ErrBadFile
		}
		g.data[path] = data
		g.Textures = append(g.Textures, Texture{Path: path, Kind: m[1], Name: strings.TrimSuffix(filepath.Base(path), ".png"), W: cfg.Width, H: cfg.Height})
	}
	sort.Slice(g.Textures, func(i, j int) bool { return g.Textures[i].Path < g.Textures[j].Path })
	for i, t := range g.Textures {
		g.byPath[t.Path] = i
	}
	return g, nil
}
