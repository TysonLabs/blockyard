// Package modrinth reads the public Modrinth catalogue of Minecraft
// plugins and mods, and downloads a file with its checksum checked.
//
// Everything that comes back is untrusted text from a public site. The
// caller bounds it before it is stored or shown.
package modrinth

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Errors a caller can tell apart.
var (
	// ErrUnavailable means the catalogue did not answer or answered with
	// an error. It is not "no results".
	ErrUnavailable = errors.New("the add-on catalogue is not answering")
	// ErrNotFound means the project or version does not exist.
	ErrNotFound = errors.New("not in the add-on catalogue")
	// ErrBadFile means a download did not match its announced size or checksum.
	ErrBadFile = errors.New("the downloaded file does not match its checksum")
	// ErrBadInput means the caller passed something that cannot be an id or a version.
	ErrBadInput = errors.New("not a valid catalogue query")
)

const (
	defaultAPI = "https://api.modrinth.com/v2"
	// downloadHost is the only host a file may come from.
	downloadHost  = "cdn.modrinth.com"
	maxJSONBytes  = 4 << 20
	searchLimit   = 20
	versionsLimit = 30
)

var (
	idRE      = regexp.MustCompile(`^[A-Za-z0-9]{4,16}$`)
	gameVerRE = regexp.MustCompile(`^[0-9]{1,2}(\.[0-9]{1,3}){1,2}$`)
)

// Client talks to the catalogue.
type Client struct {
	api string
	// allowHost reports whether a download URL's host (with its port, if
	// the URL names one) is acceptable.
	allowHost func(host string) bool
	hc        *http.Client
	userAgent string
}

// New returns a client. version goes into the User-Agent, as Modrinth asks.
func New(version string) *Client {
	return &Client{
		api:       defaultAPI,
		allowHost: func(h string) bool { return h == downloadHost },
		userAgent: "TysonLabs/blockyard/" + version,
		hc: &http.Client{
			Timeout: 5 * time.Minute,
			// A redirect could lead anywhere. None is needed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Project is a search hit.
type Project struct {
	ID          string
	Slug        string
	Title       string
	Author      string
	Description string
	License     string
	Downloads   int64
	// ClientSide says whether a player's game needs the project:
	// "required", "optional", "unsupported" or "" when not known.
	ClientSide string
}

// Version is one release of a project with its main file.
type Version struct {
	ID            string
	ProjectID     string
	VersionNumber string
	Type          string // release, beta, alpha
	Loaders       []string
	GameVersions  []string
	Published     time.Time
	Filename      string
	URL           string
	SHA512        string
	// SHA1 is the file's SHA-1 as the catalogue states it, or "".
	SHA1 string
	Size int64
}

func (c *Client) getJSON(ctx context.Context, path string, q url.Values, out any) error {
	u := c.api + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(raw) > maxJSONBytes {
		return fmt.Errorf("%w: answer too large", ErrUnavailable)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

func jsonList(items ...string) string {
	b, _ := json.Marshal(items)
	return string(b)
}

// Search finds server-side projects for a loader ("paper" or "fabric"),
// and for a Minecraft version when gameVersion is not empty.
func (c *Client) Search(ctx context.Context, query, loader, gameVersion string) ([]Project, error) {
	if loader != "paper" && loader != "fabric" || len(query) > 100 || (gameVersion != "" && !gameVerRE.MatchString(gameVersion)) {
		return nil, ErrBadInput
	}
	facets := [][]string{{"categories:" + loader}, {"server_side:required", "server_side:optional"}}
	if gameVersion != "" {
		facets = append(facets, []string{"versions:" + gameVersion})
	}
	fb, _ := json.Marshal(facets)
	var out struct {
		Hits []struct {
			ProjectID   string `json:"project_id"`
			Slug        string `json:"slug"`
			Title       string `json:"title"`
			Author      string `json:"author"`
			Description string `json:"description"`
			License     string `json:"license"`
			Downloads   int64  `json:"downloads"`
		} `json:"hits"`
	}
	q := url.Values{"query": {query}, "facets": {string(fb)}, "limit": {fmt.Sprint(searchLimit)}, "index": {"relevance"}}
	if err := c.getJSON(ctx, "/search", q, &out); err != nil {
		return nil, err
	}
	var res []Project
	for _, h := range out.Hits {
		if !idRE.MatchString(h.ProjectID) {
			continue
		}
		res = append(res, Project{ID: h.ProjectID, Slug: h.Slug, Title: h.Title, Author: h.Author, Description: h.Description, License: h.License, Downloads: h.Downloads})
	}
	return res, nil
}

// ProjectByID returns one project.
func (c *Client) ProjectByID(ctx context.Context, id string) (*Project, error) {
	if !idRE.MatchString(id) {
		return nil, ErrBadInput
	}
	var p struct {
		ID          string `json:"id"`
		Slug        string `json:"slug"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Downloads   int64  `json:"downloads"`
		Team        string `json:"team"`
		ClientSide  string `json:"client_side"`
		License     struct {
			ID string `json:"id"`
		} `json:"license"`
	}
	if err := c.getJSON(ctx, "/project/"+id, nil, &p); err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, fmt.Errorf("%w: answer is for another project", ErrUnavailable)
	}
	side := ""
	switch p.ClientSide {
	case "required", "optional", "unsupported":
		side = p.ClientSide
	}
	return &Project{ID: p.ID, Slug: p.Slug, Title: p.Title, Description: p.Description, License: p.License.ID, Downloads: p.Downloads, ClientSide: side}, nil
}

type apiVersion struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"project_id"`
	VersionNumber string    `json:"version_number"`
	Type          string    `json:"version_type"`
	Loaders       []string  `json:"loaders"`
	GameVersions  []string  `json:"game_versions"`
	Published     time.Time `json:"date_published"`
	Files         []struct {
		Filename string            `json:"filename"`
		URL      string            `json:"url"`
		Size     int64             `json:"size"`
		Primary  bool              `json:"primary"`
		Hashes   map[string]string `json:"hashes"`
	} `json:"files"`
}

// toVersion picks the main file. ok is false when the version has no
// usable file.
func (c *Client) toVersion(v apiVersion) (Version, bool) {
	if !idRE.MatchString(v.ID) || !idRE.MatchString(v.ProjectID) || len(v.Files) == 0 {
		return Version{}, false
	}
	f := v.Files[0]
	for _, x := range v.Files {
		if x.Primary {
			f = x
			break
		}
	}
	sum := strings.ToLower(f.Hashes["sha512"])
	if len(sum) != 128 || f.Size <= 0 || !c.okURL(f.URL) {
		return Version{}, false
	}
	return Version{ID: v.ID, ProjectID: v.ProjectID, VersionNumber: v.VersionNumber, Type: v.Type, Loaders: v.Loaders,
		GameVersions: v.GameVersions, Published: v.Published, Filename: f.Filename, URL: f.URL, SHA512: sum, SHA1: sha1Of(f.Hashes), Size: f.Size}, true
}

// sha1Of returns the SHA-1 of a file's hashes when it is 40 hex digits.
func sha1Of(hashes map[string]string) string {
	sum := strings.ToLower(hashes["sha1"])
	if len(sum) != 40 || strings.Trim(sum, "0123456789abcdef") != "" {
		return ""
	}
	return sum
}

func (c *Client) okURL(raw string) bool {
	u, err := url.Parse(raw)
	// u.Host carries a port when the URL has one, so a URL with a port
	// does not match the plain host name.
	return err == nil && u.Scheme == "https" && u.User == nil && c.allowHost(u.Host)
}

// Versions lists a project's versions for a loader, newest first, and for
// a Minecraft version when gameVersion is not empty.
func (c *Client) Versions(ctx context.Context, projectID, loader, gameVersion string) ([]Version, error) {
	if !idRE.MatchString(projectID) || (loader != "paper" && loader != "fabric") || (gameVersion != "" && !gameVerRE.MatchString(gameVersion)) {
		return nil, ErrBadInput
	}
	q := url.Values{"loaders": {jsonList(loader)}}
	if gameVersion != "" {
		q.Set("game_versions", jsonList(gameVersion))
	}
	var raw []apiVersion
	if err := c.getJSON(ctx, "/project/"+projectID+"/version", q, &raw); err != nil {
		return nil, err
	}
	var out []Version
	for _, v := range raw {
		if x, ok := c.toVersion(v); ok && x.ProjectID == projectID && has(x.Loaders, loader) {
			out = append(out, x)
			if len(out) == versionsLimit {
				break
			}
		}
	}
	return out, nil
}

// VersionByID returns one version. It is ErrNotFound when the version has
// no usable file.
func (c *Client) VersionByID(ctx context.Context, id string) (*Version, error) {
	if !idRE.MatchString(id) {
		return nil, ErrBadInput
	}
	var raw apiVersion
	if err := c.getJSON(ctx, "/version/"+id, nil, &raw); err != nil {
		return nil, err
	}
	v, ok := c.toVersion(raw)
	if !ok || v.ID != id {
		return nil, ErrNotFound
	}
	return &v, nil
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Download fetches rawURL into dir as "<sha512>.jar" and returns the path.
// The file is kept only when its size and SHA-512 are exactly as given. A
// file that is already there with the right content is reused.
func (c *Client) Download(ctx context.Context, rawURL, dir, wantSHA512 string, wantSize, maxSize int64) (string, error) {
	if !c.okURL(rawURL) || len(wantSHA512) != 128 || wantSize <= 0 || wantSize > maxSize {
		return "", ErrBadInput
	}
	if _, err := hex.DecodeString(wantSHA512); err != nil {
		return "", ErrBadInput
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	final := filepath.Join(dir, wantSHA512+".jar")
	if sum, size, err := FileSum(final); err == nil && sum == wantSHA512 && size == wantSize {
		return final, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: download status %d", ErrUnavailable, resp.StatusCode)
	}
	tmp, err := os.CreateTemp(dir, "download-*.part")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha512.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, wantSize+1))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if n != wantSize || hex.EncodeToString(h.Sum(nil)) != wantSHA512 {
		return "", ErrBadFile
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return "", err
	}
	return final, nil
}

// FileSum returns the SHA-512 (lower-case hex) and the size of a file.
func FileSum(path string) (sum string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha512.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
