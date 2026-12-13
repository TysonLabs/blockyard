// Package mrpack writes a Modrinth modpack file (.mrpack): a small zip
// with one index that names the Minecraft version, the mod loader and the
// mods with their download links and checksums. A launcher (the Modrinth
// app, Prism Launcher and others) installs a game from it. The file holds
// no mod itself: a launcher downloads each mod from Modrinth.
package mrpack

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// File is one mod of a modpack.
type File struct {
	// Name is the file name, without a folder: lithium-1.2.jar.
	Name   string
	SHA1   string
	SHA512 string
	// URL is the download link on Modrinth's file host.
	URL  string
	Size int64
	// Optional: a player's game can use the mod but does not need it.
	Optional bool
}

// DownloadHost is the only host a modpack's links may point to.
const DownloadHost = "cdn.modrinth.com"

var (
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,120}\.jar$`)
	sha1RE    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha512RE  = regexp.MustCompile(`^[0-9a-f]{128}$`)
	versionRE = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){1,3}$`)
)

// ErrBad means the facts given cannot make a modpack file.
var ErrBad = errors.New("mrpack: the facts do not make a modpack file")

// Build returns the bytes of a .mrpack for a Fabric game. The same facts
// give the same bytes.
func Build(name, versionID, minecraft, fabricLoader string, files []File) ([]byte, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len(name) > 100 || versionID == "" || len(versionID) > 60 || !versionRE.MatchString(minecraft) || !versionRE.MatchString(fabricLoader) || len(files) == 0 || len(files) > 500 {
		return nil, ErrBad
	}
	type entry struct {
		Path      string            `json:"path"`
		Hashes    map[string]string `json:"hashes"`
		Env       map[string]string `json:"env"`
		Downloads []string          `json:"downloads"`
		FileSize  int64             `json:"fileSize"`
	}
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	entries := make([]entry, 0, len(sorted))
	for i, f := range sorted {
		u, err := url.Parse(f.URL)
		if err != nil || u.Scheme != "https" || u.Host != DownloadHost || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			!nameRE.MatchString(f.Name) || !sha1RE.MatchString(f.SHA1) || !sha512RE.MatchString(f.SHA512) || f.Size <= 0 ||
			(i > 0 && sorted[i-1].Name == f.Name) {
			return nil, ErrBad
		}
		client := "required"
		if f.Optional {
			client = "optional"
		}
		entries = append(entries, entry{
			Path:      "mods/" + f.Name,
			Hashes:    map[string]string{"sha1": f.SHA1, "sha512": f.SHA512},
			Env:       map[string]string{"client": client, "server": "unsupported"},
			Downloads: []string{u.String()},
			FileSize:  f.Size,
		})
	}
	index, err := json.MarshalIndent(map[string]any{
		"formatVersion": 1,
		"game":          "minecraft",
		"versionId":     versionID,
		"name":          name,
		"files":         entries,
		"dependencies":  map[string]string{"minecraft": minecraft, "fabric-loader": fabricLoader},
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "modrinth.index.json", Method: zip.Deflate, Modified: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(index); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
