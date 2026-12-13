// Package pack reads and checks Minecraft resource packs ("texture
// packs"): a zip file with pack.mcmeta at its top and the game's files
// under assets/.
//
// A pack is somebody else's file. Blockyard never unpacks one to disk and
// never runs anything from it; it reads names, sizes and single entries
// with a size limit. What it accepts is offered to players' games, so the
// check is strict about what kinds of file a pack may hold.
package pack

import (
	"archive/zip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

// Limits of one pack.
const (
	// MaxBytes is the largest pack file. The game refuses to download a
	// larger one.
	MaxBytes = 250 << 20
	// MaxUnpackedBytes is the largest sum of the declared entry sizes.
	MaxUnpackedBytes = 1 << 30
	MaxEntries       = 20000
	maxNameLen       = 240
	maxMetaBytes     = 64 << 10
	// MaxPreviewBytes is the largest entry the portal shows.
	MaxPreviewBytes = 8 << 20
)

// ErrBadPack is a refusal. Its message is a sentence for the person who
// sent the file; it holds no text from the file except a checked name.
type ErrBadPack struct{ Reason string }

func (e *ErrBadPack) Error() string { return e.Reason }

func bad(format string, a ...any) error { return &ErrBadPack{Reason: fmt.Sprintf(format, a...)} }

// IsBad reports whether err is a refusal of the file, and its sentence.
func IsBad(err error) (string, bool) {
	var b *ErrBadPack
	if errors.As(err, &b) {
		return b.Reason, true
	}
	return "", false
}

// allowedExt are the kinds of file the game reads from a resource pack.
var allowedExt = map[string]string{
	".png":        "image",
	".json":       "text",
	".mcmeta":     "text",
	".txt":        "text",
	".md":         "text",
	".lang":       "text",
	".properties": "text",
	".fsh":        "text",
	".vsh":        "text",
	".glsl":       "text",
	".ogg":        "sound",
	".ttf":        "font",
	".otf":        "font",
}

// Entry is one file of a pack.
type Entry struct {
	Name string
	Size int64
	Kind string // image, text, sound, font
}

// Info is what the check found.
type Info struct {
	// Format is the pack format number of pack.mcmeta, or 0 when the file
	// states a range only.
	Format int
	// MinFormat and MaxFormat are the stated range, or 0.
	MinFormat, MaxFormat int
	// Description is the description of pack.mcmeta when it is plain
	// text, as one line.
	Description string
	Entries     []Entry
	Unpacked    int64
}

// cleanName checks an entry name. The zip format uses forward slashes.
func cleanName(name string) bool {
	if name == "" || len(name) > maxNameLen || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '\\' || r == ':' {
			return false
		}
	}
	if strings.HasPrefix(name, "/") || path.Clean(name) != strings.TrimSuffix(name, "/") {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// shown makes a name safe to put in a refusal sentence.
func shown(name string) string {
	if !utf8.ValidString(name) {
		return "(a name that is not text)"
	}
	var b strings.Builder
	for _, r := range name {
		if b.Len() >= 80 {
			b.WriteString("...")
			break
		}
		if r < 0x20 || r == 0x7f {
			r = '?'
		}
		b.WriteRune(r)
	}
	return `"` + b.String() + `"`
}

// Check reads a pack of size bytes and returns what it holds, or an
// *ErrBadPack.
func Check(r io.ReaderAt, size int64) (*Info, error) {
	if size <= 0 || size > MaxBytes {
		return nil, bad("the file must be a zip of at most %d MB", MaxBytes>>20)
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, bad("the file is not a zip file that can be read")
	}
	if len(zr.File) > MaxEntries {
		return nil, bad("the pack holds more than %d files", MaxEntries)
	}
	info := &Info{}
	seen := map[string]bool{}
	var meta *zip.File
	nested := ""
	var outside []string
	for _, f := range zr.File {
		name := f.Name
		if !cleanName(name) {
			return nil, bad("the pack holds a file with a name that is not allowed: %s", shown(name))
		}
		if strings.HasSuffix(name, "/") || f.FileInfo().IsDir() {
			continue
		}
		if !f.FileInfo().Mode().IsRegular() {
			return nil, bad("the pack holds something that is not a plain file: %s", shown(name))
		}
		// Windows and macOS treat names that differ only in case as one.
		key := strings.ToLower(name)
		if seen[key] {
			return nil, bad("the pack holds the same file twice: %s", shown(name))
		}
		seen[key] = true
		kind, ok := allowedExt[strings.ToLower(path.Ext(name))]
		if !ok {
			return nil, bad("the pack holds a kind of file the game does not use: %s. Take it out and zip the pack again", shown(name))
		}
		if !strings.Contains(name, "/") {
			if name != "pack.mcmeta" && name != "pack.png" && kind != "text" {
				return nil, bad("only pack.mcmeta, pack.png and text files can be at the top of the pack, not %s", shown(name))
			}
		} else if !strings.HasPrefix(name, "assets/") {
			if strings.HasSuffix(name, "/pack.mcmeta") && strings.Count(name, "/") == 1 {
				nested = name
			}
			if kind != "text" {
				// Allowed only inside an overlay folder that pack.mcmeta
				// names; that is known after the loop.
				outside = append(outside, name)
			}
		}
		usize := int64(f.UncompressedSize64)
		if usize < 0 || usize > MaxUnpackedBytes {
			return nil, bad("the pack is too large when unpacked")
		}
		info.Unpacked += usize
		if info.Unpacked > MaxUnpackedBytes {
			return nil, bad("the pack is too large when unpacked")
		}
		if name == "pack.mcmeta" {
			meta = f
		}
		info.Entries = append(info.Entries, Entry{Name: name, Size: usize, Kind: kind})
	}
	if meta == nil {
		if nested != "" {
			return nil, bad("pack.mcmeta is inside a folder (%s). Zip the contents of that folder, not the folder", shown(nested))
		}
		return nil, bad("the zip has no pack.mcmeta at its top, so it is not a resource pack")
	}
	raw, err := readEntry(meta, maxMetaBytes)
	if err != nil {
		return nil, bad("pack.mcmeta cannot be read")
	}
	var doc struct {
		Pack *struct {
			PackFormat  json.RawMessage `json:"pack_format"`
			MinFormat   json.RawMessage `json:"min_format"`
			MaxFormat   json.RawMessage `json:"max_format"`
			Description json.RawMessage `json:"description"`
		} `json:"pack"`
		Overlays struct {
			Entries []struct {
				Directory string `json:"directory"`
			} `json:"entries"`
		} `json:"overlays"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Pack == nil {
		return nil, bad(`pack.mcmeta is not valid: it must be JSON with a "pack" part`)
	}
	info.Format = formatNumber(doc.Pack.PackFormat)
	info.MinFormat = formatNumber(doc.Pack.MinFormat)
	info.MaxFormat = formatNumber(doc.Pack.MaxFormat)
	if info.Format == 0 && info.MinFormat == 0 {
		return nil, bad(`pack.mcmeta does not say which Minecraft version the pack is for (it has no "pack_format")`)
	}
	// A pack for more than one Minecraft version keeps extra copies of
	// its files in overlay folders: <folder>/assets/...
	overlays := map[string]bool{}
	for _, o := range doc.Overlays.Entries {
		overlays[o.Directory] = true
	}
	for _, name := range outside {
		dir, rest, _ := strings.Cut(name, "/")
		if !overlays[dir] || !strings.HasPrefix(rest, "assets/") {
			return nil, bad("the game's files must be in the assets folder: %s is outside it", shown(name))
		}
	}
	var text string
	if json.Unmarshal(doc.Pack.Description, &text) == nil {
		info.Description = oneLine(text, 200)
	}
	sort.Slice(info.Entries, func(i, j int) bool { return info.Entries[i].Name < info.Entries[j].Name })
	return info, nil
}

// formatNumber reads a pack format and returns its major number. Newer
// Minecraft versions write it as 69, 69.0 or [69, 0].
func formatNumber(raw json.RawMessage) int {
	major := func(f float64) int {
		if f >= 1 && f < 100000 {
			return int(f)
		}
		return 0
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		return major(n)
	}
	var list []float64
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return major(list[0])
	}
	return 0
}

func oneLine(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		// Minecraft colour codes are a section sign and one character.
		if r < 0x20 || r == 0x7f {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		if b.Len()+utf8.RuneLen(r) > max {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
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

// ErrNoEntry means the pack has no such file, or it cannot be shown.
var ErrNoEntry = errors.New("no such file in the pack")

// ReadEntry returns one file of a checked pack and its kind, for the
// portal's preview. The entry must be at most MaxPreviewBytes.
func ReadEntry(r io.ReaderAt, size int64, name string) ([]byte, string, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, "", err
	}
	for _, f := range zr.File {
		if f.Name != name || strings.HasSuffix(f.Name, "/") {
			continue
		}
		kind, ok := allowedExt[strings.ToLower(path.Ext(name))]
		if !ok || !cleanName(name) {
			return nil, "", ErrNoEntry
		}
		data, err := readEntry(f, MaxPreviewBytes)
		if err != nil {
			return nil, "", ErrNoEntry
		}
		return data, kind, nil
	}
	return nil, "", ErrNoEntry
}

// Sum returns the checksums of a file as small hex characters: SHA-1,
// which the game uses to know a pack it already has, and SHA-256, which
// Blockyard names the stored file by.
func Sum(r io.Reader) (sha1Hex, sha256Hex string, size int64, err error) {
	h1, h2 := sha1.New(), sha256.New()
	n, err := io.Copy(io.MultiWriter(h1, h2), r)
	if err != nil {
		return "", "", 0, err
	}
	return hex.EncodeToString(h1.Sum(nil)), hex.EncodeToString(h2.Sum(nil)), n, nil
}
