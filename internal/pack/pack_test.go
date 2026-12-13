package pack

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// Zip builds a zip from name/content pairs, in order.
func Zip(t testing.TB, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i+1 < len(files); i += 2 {
		w, err := zw.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(files[i+1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const meta = `{"pack":{"pack_format":46,"description":"A §atest\npack"}}`

func check(data []byte) (*Info, error) { return Check(bytes.NewReader(data), int64(len(data))) }

func TestCheck_GoodPack(t *testing.T) {
	data := Zip(t, "pack.mcmeta", meta, "pack.png", "png", "assets/", "", "assets/minecraft/textures/block/stone.png", "png!",
		"assets/minecraft/sounds/x.ogg", "ogg", "assets/minecraft/lang/en_us.json", "{}", "README.txt", "hi", "credits/people.md", "x")
	info, err := check(data)
	if err != nil {
		t.Fatal(err)
	}
	if info.Format != 46 || info.Description != "A §atest pack" || len(info.Entries) != 7 || info.Unpacked < 21 {
		t.Fatalf("info = %+v", info)
	}
	if info.Entries[0].Name != "README.txt" || info.Entries[2].Kind != "sound" {
		t.Fatalf("entries are not sorted or typed: %+v", info.Entries)
	}
	got, kind, err := ReadEntry(bytes.NewReader(data), int64(len(data)), "assets/minecraft/textures/block/stone.png")
	if err != nil || kind != "image" || string(got) != "png!" {
		t.Fatalf("ReadEntry = %q %q %v", got, kind, err)
	}
	for _, name := range []string{"assets/", "nope.png", "../pack.mcmeta", ""} {
		if _, _, err := ReadEntry(bytes.NewReader(data), int64(len(data)), name); err != ErrNoEntry {
			t.Errorf("ReadEntry(%q) = %v", name, err)
		}
	}
}

// Real packs hold files the game does not read. They are accepted and
// listed; only kinds that a computer runs are refused.
func TestCheck_OtherFilesAreAccepted(t *testing.T) {
	info, err := check(Zip(t, "pack.mcmeta", meta, "LICENSE", "x", ".DS_Store", "x", "assets/minecraft/optifine/cem/allay.jem", "{}",
		"v2/assets/minecraft/textures/a.png", "1", "notes/idea.json5", "{}", "preview.png", "p", "assets/x.unknownkind", "?"))
	if err != nil || len(info.Entries) != 8 {
		t.Fatalf("%+v, %v", info, err)
	}
	for _, e := range info.Entries {
		want := "other"
		if strings.HasSuffix(e.Name, ".png") {
			want = "image"
		}
		if e.Kind != want {
			t.Errorf("%s is %q", e.Name, e.Kind)
		}
	}
}

func TestCheck_Formats(t *testing.T) {
	for metaText, want := range map[string][3]int{
		"\xef\xbb\xbf" + `{"pack":{"pack_format":15,"description":"bom"}}`:            {15, 0, 0},
		`{"pack":{"pack_format":15,"description":{"text":"x"}}}`:                      {15, 0, 0},
		`{"pack":{"pack_format":69.0,"min_format":69,"max_format":[75,0]}}`:           {69, 69, 75},
		`{"pack":{"min_format":[84,0],"max_format":88.0,"description":"x"}}`:          {0, 84, 88},
		`{"pack":{"pack_format":34,"supported_formats":[34,46],"description":["a"]}}`: {34, 0, 0},
	} {
		info, err := check(Zip(t, "pack.mcmeta", metaText))
		if err != nil || [3]int{info.Format, info.MinFormat, info.MaxFormat} != want {
			t.Errorf("%s: %+v, %v", metaText, info, err)
		}
	}
}

func TestCheck_Refusals(t *testing.T) {
	cases := map[string][]string{
		"not a resource pack":      {"assets/minecraft/textures/a.png", "x"},
		"inside a folder":          {"MyPack/pack.mcmeta", meta, "MyPack/readme.txt", "x"},
		"a program, a script":      {"pack.mcmeta", meta, "assets/minecraft/run.exe", "MZ"},
		"archive: \"evil.js":       {"pack.mcmeta", meta, "evil.js", "x"},
		"archive: \"a.ZIP":         {"pack.mcmeta", meta, "a.ZIP", "PK"},
		"archive: \"assets/x.html": {"pack.mcmeta", meta, "assets/x.html", "<script>"},
		"archive: \"assets/x.SVG":  {"pack.mcmeta", meta, "assets/x.SVG", "<svg>"},
		"archive: \"mods/a.jar":    {"pack.mcmeta", meta, "mods/a.jar", "PK"},
		"archive: \"x.desktop":     {"pack.mcmeta", meta, "x.desktop", "[Desktop Entry]"},
		"archive: \"run.command":   {"pack.mcmeta", meta, "run.command", "#!/bin/sh"},
		"name that is not allowed": {"pack.mcmeta", meta, "assets/../../etc/passwd.txt", "x"},
		"not allowed: \"/abs":      {"pack.mcmeta", meta, "/abs.txt", "x"},
		"not allowed: \"a\\b":      {"pack.mcmeta", meta, "a\\b.txt", "x"},
		"not allowed: \"assets/a?": {"pack.mcmeta", meta, "assets/a\nb.png", "x"},
		"same file twice":          {"pack.mcmeta", meta, "assets/A.png", "1", "assets/a.png", "2"},
		"must be JSON":             {"pack.mcmeta", "not json"},
		`has no "pack_format"`:     {"pack.mcmeta", `{"pack":{"description":"x"}}`},
		"it must be JSON":          {"pack.mcmeta", `{"nope":1}`},
	}
	for want, files := range cases {
		_, err := check(Zip(t, files...))
		reason, isBad := IsBad(err)
		if !isBad || !strings.Contains(reason, want) {
			t.Errorf("%v: %q, want a refusal with %q", files[len(files)-2], reason, want)
		}
		if strings.ContainsAny(reason, "\n\r") {
			t.Errorf("refusal holds a line break: %q", reason)
		}
	}
	if _, ok := IsBad(func() error { _, err := check([]byte("this is not a zip")); return err }()); !ok {
		t.Error("a file that is no zip was not refused")
	}
	if _, ok := IsBad(func() error { _, err := Check(bytes.NewReader(nil), MaxBytes+1); return err }()); !ok {
		t.Error("a file over the limit was not refused")
	}
}

// A zip entry can claim to be small and unpack to much more. The preview
// and the mcmeta read stop at their limit.
func TestCheck_LargeEntriesAreBounded(t *testing.T) {
	big := strings.Repeat("a", maxMetaBytes+10)
	if _, err := check(Zip(t, "pack.mcmeta", big)); err == nil {
		t.Fatal("a pack.mcmeta over the limit was read")
	}
	data := Zip(t, "pack.mcmeta", meta, "assets/huge.png", strings.Repeat("\x00", MaxPreviewBytes+1))
	if _, err := check(data); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadEntry(bytes.NewReader(data), int64(len(data)), "assets/huge.png"); err != ErrNoEntry {
		t.Fatalf("a picture over the preview limit was read: %v", err)
	}
	var many []string
	many = append(many, "pack.mcmeta", meta)
	for i := 0; i <= MaxEntries; i++ {
		many = append(many, "assets/f"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+itoa(i)+".txt", "")
	}
	if reason, _ := IsBad(func() error { _, err := check(Zip(t, many...)); return err }()); !strings.Contains(reason, "more than") {
		t.Fatalf("too many files: %q", reason)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

func TestSum(t *testing.T) {
	s1, s256, n, err := Sum(strings.NewReader("abc"))
	if err != nil || n != 3 || s1 != "a9993e364706816aba3e25717850c26c9cd0d89d" || s256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("Sum = %s %s %d %v", s1, s256, n, err)
	}
}
