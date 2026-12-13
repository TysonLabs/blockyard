package pack

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func testPNG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCleanPNG(t *testing.T) {
	in := testPNG(t, 16, 16, color.NRGBA{R: 200, G: 10, B: 30, A: 128})
	// Bytes after the picture do not survive.
	out, err := CleanPNG(append(append([]byte{}, in...), []byte("<script>alert(1)</script>")...), 16, 16)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("script")) {
		t.Fatal("bytes after the picture were kept")
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil || img.Bounds().Dx() != 16 {
		t.Fatalf("cleaned picture: %v", err)
	}
	if got := color.NRGBAModel.Convert(img.At(3, 3)).(color.NRGBA); got != (color.NRGBA{R: 200, G: 10, B: 30, A: 128}) {
		t.Fatalf("pixel = %+v", got)
	}
	for name, bad := range map[string][]byte{"not a png": []byte("GIF89a"), "empty": nil, "wrong size": testPNG(t, 32, 16, color.Black), "cut": in[:40]} {
		if _, err := CleanPNG(bad, 16, 16); err != ErrBadPicture {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A header that claims a huge picture is refused before it is decoded.
	huge := append([]byte{}, in...)
	copy(huge[16:24], []byte{0, 0, 0x40, 0, 0, 0, 0x40, 0})
	if _, err := CleanPNG(huge, 16, 16); err != ErrBadPicture {
		t.Fatalf("huge header: %v", err)
	}
	if _, err := CleanPNG(in, 5000, 5000); err != ErrBadPicture {
		t.Fatalf("huge wanted size: %v", err)
	}
}

func TestBuild_IsAPackAndStable(t *testing.T) {
	files := []BuildFile{
		{Path: "assets/minecraft/textures/item/apple.png", PNG: testPNG(t, 16, 16, color.White)},
		{Path: "assets/minecraft/textures/block/stone.png", PNG: testPNG(t, 16, 16, color.Black)},
	}
	a, err := Build("My pack\nline two", 46, files)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Build("My pack\nline two", 46, []BuildFile{files[1], files[0]})
	if !bytes.Equal(a, b) {
		t.Fatal("the same pictures gave different bytes")
	}
	info, err := Check(bytes.NewReader(a), int64(len(a)))
	if err != nil || info.Format != 46 || info.Description != "My pack line two" || len(info.Entries) != 3 {
		t.Fatalf("built pack does not pass the check: %+v, %v", info, err)
	}
	newer, _ := Build("x", 69, files)
	if info, err := Check(bytes.NewReader(newer), int64(len(newer))); err != nil || info.MinFormat != 69 || info.MaxFormat != 69 {
		t.Fatalf("format 69: %+v, %v", info, err)
	}
	for name, bad := range map[string][]BuildFile{
		"nothing":    nil,
		"twice":      {files[0], files[0]},
		"not a png":  {{Path: "assets/minecraft/textures/block/x.json", PNG: []byte("{}")}},
		"bad name":   {{Path: "../x.png", PNG: files[0].PNG}},
		"empty file": {{Path: "assets/a.png"}},
	} {
		if _, err := Build("x", 46, bad); err == nil {
			t.Errorf("%s: built", name)
		}
	}
}
