package pack

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"sort"
	"time"
)

// ErrBadPicture means the bytes are not a PNG of the wanted size.
var ErrBadPicture = errors.New("that is not a picture of the right size")

// maxSide is the longest side of a picture the creator handles.
const maxSide = 1024

// PNGSize reads the width and height of a PNG without decoding the
// picture. A picture with a side over maxSide is refused.
func PNGSize(data []byte) (w, h int, err error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide {
		return 0, 0, ErrBadPicture
	}
	return cfg.Width, cfg.Height, nil
}

// CleanPNG decodes a PNG that came from a browser and writes it again.
// What is stored and later sent to players is therefore a picture that
// Blockyard made: no extra chunks, no text, nothing but pixels. A
// see-through pixel keeps no colour, as in a browser's canvas, so the
// same picture always gives the same bytes. The picture must be w by h.
func CleanPNG(data []byte, w, h int) ([]byte, error) {
	if w <= 0 || h <= 0 || w > maxSide || h > maxSide {
		return nil, ErrBadPicture
	}
	// Read the size first: a small file can claim a huge picture.
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != w || cfg.Height != h {
		return nil, ErrBadPicture
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrBadPicture
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i+3] == 0 {
			out.Pix[i], out.Pix[i+1], out.Pix[i+2] = 0, 0, 0
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildFile is one picture of a pack to build.
type BuildFile struct {
	Path string // assets/minecraft/textures/block/stone.png
	PNG  []byte
}

// Build makes a resource pack zip from pictures. The same input gives the
// same bytes, so a build without changes is known as such.
//
// format is the pack format of the Minecraft version the pack is for.
func Build(description string, format int, files []BuildFile) ([]byte, error) {
	if format <= 0 || len(files) == 0 || len(files) > MaxEntries-1 {
		return nil, errors.New("pack build: nothing to build, or too much")
	}
	meta := map[string]any{"pack_format": format, "description": oneLine(description, 200)}
	// From format 65 on the game wants the range it supports as well.
	if format >= 65 {
		meta["min_format"], meta["max_format"] = format, format
	}
	metaJSON, err := json.MarshalIndent(map[string]any{"pack": meta}, "", "  ")
	if err != nil {
		return nil, err
	}
	sorted := append([]BuildFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// A fixed time keeps the bytes the same from build to build.
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(name string, data []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: stamp})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if err := add("pack.mcmeta", metaJSON); err != nil {
		return nil, err
	}
	for i, f := range sorted {
		if !cleanName(f.Path) || kindOf(f.Path) != "image" || len(f.PNG) == 0 || (i > 0 && sorted[i-1].Path == f.Path) {
			return nil, errors.New("pack build: a file is not a picture with a clean name")
		}
		if err := add(f.Path, f.PNG); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
