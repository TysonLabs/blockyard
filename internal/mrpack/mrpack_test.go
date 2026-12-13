package mrpack

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func good() File {
	return File{Name: "fabric-api-0.119.4+1.21.4.jar", SHA1: strings.Repeat("a", 40), SHA512: strings.Repeat("b", 128),
		URL: "https://cdn.modrinth.com/data/P7dR8mSH/versions/p96k10UR/fabric-api-0.119.4%2B1.21.4.jar", Size: 2149128}
}

func TestBuild(t *testing.T) {
	second := good()
	second.Name, second.Optional = "alpha.jar", true
	data, err := Build("  Our\nserver ", "2026-12-13", "1.21.4", "0.20.1", []File{good(), second})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Build("Our server", "2026-12-13", "1.21.4", "0.20.1", []File{second, good()})
	if !bytes.Equal(data, again) {
		t.Fatal("the same facts gave different bytes")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "modrinth.index.json" {
		t.Fatalf("zip: %v", err)
	}
	rc, _ := zr.File[0].Open()
	raw, _ := io.ReadAll(rc)
	var doc struct {
		FormatVersion int               `json:"formatVersion"`
		Game          string            `json:"game"`
		Name          string            `json:"name"`
		Dependencies  map[string]string `json:"dependencies"`
		Files         []struct {
			Path      string            `json:"path"`
			Hashes    map[string]string `json:"hashes"`
			Env       map[string]string `json:"env"`
			Downloads []string          `json:"downloads"`
			FileSize  int64             `json:"fileSize"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.FormatVersion != 1 || doc.Game != "minecraft" || doc.Name != "Our server" || doc.Dependencies["minecraft"] != "1.21.4" || doc.Dependencies["fabric-loader"] != "0.20.1" || len(doc.Files) != 2 {
		t.Fatalf("index = %s", raw)
	}
	if f := doc.Files[0]; f.Path != "mods/alpha.jar" || f.Env["client"] != "optional" || f.Env["server"] != "unsupported" {
		t.Fatalf("first file = %+v", f)
	}
	if f := doc.Files[1]; f.Path != "mods/fabric-api-0.119.4+1.21.4.jar" || f.Env["client"] != "required" || f.FileSize != 2149128 ||
		f.Downloads[0] != good().URL || len(f.Hashes["sha1"]) != 40 || len(f.Hashes["sha512"]) != 128 {
		t.Fatalf("second file = %+v", f)
	}

	bad := func(change func(*File)) []File { f := good(); change(&f); return []File{f} }
	for name, files := range map[string][]File{
		"no files":        nil,
		"same name twice": {good(), good()},
		"other host":      bad(func(f *File) { f.URL = "https://evil.example/x.jar" }),
		"look-alike host": bad(func(f *File) { f.URL = "https://cdn.modrinth.com.evil.example/x.jar" }),
		"http":            bad(func(f *File) { f.URL = "http://cdn.modrinth.com/x.jar" }),
		"user in link":    bad(func(f *File) { f.URL = "https://a@cdn.modrinth.com/x.jar" }),
		"port in link":    bad(func(f *File) { f.URL = "https://cdn.modrinth.com:444/x.jar" }),
		"query in link":   bad(func(f *File) { f.URL = "https://cdn.modrinth.com/x.jar?to=evil" }),
		"path in name":    bad(func(f *File) { f.Name = "../x.jar" }),
		"folder in name":  bad(func(f *File) { f.Name = "a/x.jar" }),
		"not a jar":       bad(func(f *File) { f.Name = "x.exe" }),
		"short sha1":      bad(func(f *File) { f.SHA1 = "abc" }),
		"upper sha512":    bad(func(f *File) { f.SHA512 = strings.Repeat("B", 128) }),
		"no size":         bad(func(f *File) { f.Size = 0 }),
	} {
		if _, err := Build("x", "v", "1.21.4", "0.20.1", files); err != ErrBad {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string][4]string{
		"no name":       {"  ", "v", "1.21.4", "0.20.1"},
		"no version id": {"x", "", "1.21.4", "0.20.1"},
		"LATEST":        {"x", "v", "LATEST", "0.20.1"},
		"odd loader":    {"x", "v", "1.21.4", "0.20.1\"}"},
	} {
		if _, err := Build(c[0], c[1], c[2], c[3], []File{good()}); err != ErrBad {
			t.Errorf("%s: %v", name, err)
		}
	}
}
