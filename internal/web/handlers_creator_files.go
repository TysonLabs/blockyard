package web

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/TysonLabs/blockyard/internal/store"
	"github.com/TysonLabs/blockyard/internal/vanilla"
)

// Pictures made in another program (GIMP, Paint.NET, Aseprite …) come in
// and go out here: one picture, many pictures, or a zip of the folder
// that "Download all pictures" gave.

const (
	// maxPictureUpload is the size of one upload: PNG files and zips.
	maxPictureUpload = 24 << 20
	// maxUploadFiles is how many files one upload may hold.
	maxUploadFiles = 300
	// maxZipEntries is how many zip entries are looked at in one upload.
	maxZipEntries = 6000
	// maxUnzipped is how many bytes are read out of the zips of one upload.
	maxUnzipped = 96 << 20
	// skippedShown is how many skipped files the page names.
	skippedShown = 12

	texturePrefix = "assets/minecraft/textures/"
)

const exportReadMe = `These are the pictures of your Blockyard pack "%NAME%" for Minecraft %VERSION%.

How to use them
  1. Open a picture in GIMP (or another paint program).
     Blocks are in  assets/minecraft/textures/block
     Items are in   assets/minecraft/textures/item
  2. Paint. Keep the picture square, and keep its file name.
  3. In GIMP: File > Export As... and keep the name ending in .png
     (File > Save makes an .xcf file, which the game cannot read).
  4. In Blockyard, open your pack in the Pack creator and press
     "Upload pictures". Choose the PNG files you changed, or zip this
     whole folder and choose the zip. Pictures you did not change are
     left alone.
  5. Press "Build the pack", choose the pack on the server page, and
     start the server again.

Sizes
  A picture may be as large as the game's own (most are 16 by 16), or
  2, 4 or 8 times as fine: 32, 64 or 128 pixels a side.

The Pack creator has a page "How it works" with more.
`

// handleProjectExport sends every picture the creator handles as one zip,
// in the folders a pack uses: the person's own where there is one, the
// game's elsewhere.
func (s *Server) handleProjectExport(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	painted, err := s.store.Painted(r.Context(), p.ID, true)
	if err != nil {
		s.log.Error("painted read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The pack could not be read. Try again.")
		return
	}
	own := map[string][]byte{}
	for _, t := range painted {
		own[t.Path] = t.PNG
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	stamp := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(name string, data []byte) error {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: stamp})
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return err
	}
	readMe := strings.NewReplacer("%NAME%", p.Name, "%VERSION%", p.Version).Replace(exportReadMe)
	err = add("READ ME.txt", []byte(strings.ReplaceAll(readMe, "\n", "\r\n")))
	for _, t := range game.Textures {
		if err != nil {
			break
		}
		if !paintable(t) {
			continue
		}
		data := own[t.Path]
		if data == nil {
			if data, err = game.Read(t.Path); err != nil {
				err = nil // the game file lacks it: leave it out
				continue
			}
		}
		err = add(t.Path, data)
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		s.log.Error("picture export failed", "project_id", p.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "The pictures could not be packed. Try again.")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="pack-`+strconv.FormatInt(p.ID, 10)+`-pictures.zip"`)
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Write(buf.Bytes())
}

type skippedFile struct {
	Name string
	Why  string
}

// uploadResult is what an upload did, for the page.
type uploadResult struct {
	Saved int // pictures that are now the person's
	Same  int // pictures that were not changed: nothing to do
	// Skipped names files that were not used, at most skippedShown;
	// SkippedMore counts the rest.
	Skipped     []skippedFile
	SkippedMore int
}

// pictureUploadFiles returns the files the form names for import after
// checking every file part in the request. File parts under another field
// still cost memory and disk while multipart parsing, so they count too.
func pictureUploadFiles(form *multipart.Form) ([]*multipart.FileHeader, bool) {
	if form == nil {
		return nil, true
	}
	count := 0
	var size int64
	for _, files := range form.File {
		for _, fh := range files {
			count++
			if count > maxUploadFiles || fh.Size < 0 || fh.Size > maxPictureUpload-size {
				return nil, false
			}
			size += fh.Size
		}
	}
	return form.File["files"], true
}

func zipPictureFits(size uint64, unzipped int64) bool {
	remaining := int64(maxUnzipped) - unzipped
	return size <= store.MaxTextureBytes && remaining > 0 && size <= uint64(remaining)
}

func zipEntriesFit(looked, entries int) bool {
	return looked >= 0 && entries >= 0 && looked <= maxZipEntries && entries <= maxZipEntries-looked
}

func (u *uploadResult) skip(name, why string) {
	if len(u.Skipped) < skippedShown {
		u.Skipped = append(u.Skipped, skippedFile{Name: clipText(name, 80), Why: why})
		return
	}
	u.SkippedMore++
}

// zipTexturePath finds the game path a zip entry is meant for. A zip of a
// folder has that folder's name in front, so the path is searched for,
// and "block/stone.png" alone is understood too.
func zipTexturePath(name string) string {
	name = strings.ToLower(path.Clean(strings.ReplaceAll(name, `\`, "/")))
	if i := strings.LastIndex(name, texturePrefix); i >= 0 {
		return name[i:]
	}
	dir, file := path.Split(name)
	switch path.Base(dir) {
	case "block", "item":
		return texturePrefix + path.Base(dir) + "/" + file
	}
	return ""
}

// handleProjectUpload takes pictures made in another program. Each one
// goes through the same door as a picture from the painter: it must be a
// PNG of a size its texture takes, and it is decoded and written again.
func (s *Server) handleProjectUpload(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	ctx := r.Context()
	// From a picture's own page the upload is for that picture, whatever
	// the file is called.
	var single *vanilla.Texture
	if raw := r.PostForm.Get("path"); raw != "" {
		t, ok := texturePath(game, raw)
		if !ok {
			s.renderError(w, r, http.StatusNotFound, "The game has no such picture, or the painter cannot open it.")
			return
		}
		single = &t
	}
	kind := "block"
	if r.PostForm.Get("kind") == "item" {
		kind = "item"
	}
	refuse := func(text string) {
		if single != nil {
			s.renderPaint(w, r, http.StatusUnprocessableEntity, p, *single, text)
			return
		}
		r.URL.RawQuery = "kind=" + kind
		s.renderProject(w, r, http.StatusUnprocessableEntity, p, game, text)
	}
	files, withinLimits := pictureUploadFiles(r.MultipartForm)
	if len(files) == 0 {
		refuse("Choose a PNG file first.")
		return
	}
	if !withinLimits || (single != nil && len(files) != 1) {
		refuse("Those are too many files, or too much data, for one upload.")
		return
	}
	paintedNow, err := s.store.Painted(ctx, p.ID, false)
	if err != nil {
		s.log.Error("painted list failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The pack could not be read. Try again.")
		return
	}
	isPainted := map[string]bool{}
	for _, t := range paintedNow {
		isPainted[t.Path] = true
	}
	res := &uploadResult{}
	var fatal error
	// take stores one picture and files the outcome.
	take := func(name string, t vanilla.Texture, data []byte) {
		took, err := s.takePicture(ctx, p, game, t, data, isPainted[t.Path])
		switch {
		case errors.Is(err, errPictureSize):
			res.skip(name, "not a size this picture takes ("+sizeList(t)+")")
		case errors.Is(err, store.ErrBadTexture):
			res.skip(name, "not a PNG picture")
		case errors.Is(err, store.ErrTooManyTextures):
			res.skip(name, "the pack has too many pictures")
		case err != nil:
			fatal = err
		case took == tookSaved:
			res.Saved++
			isPainted[t.Path] = true
		case took == tookReset:
			res.Same++
			delete(isPainted, t.Path)
		default:
			res.Same++
		}
	}
	unzipped := int64(0)
	zipEntries := 0
	for _, fh := range files {
		if fatal != nil {
			break
		}
		name := path.Base(strings.ReplaceAll(fh.Filename, `\`, "/"))
		lower := strings.ToLower(name)
		f, err := fh.Open()
		if err != nil {
			fatal = err
			break
		}
		switch {
		case strings.HasSuffix(lower, ".png"):
			t, ok := vanilla.Texture{}, false
			if single != nil {
				t, ok = *single, true
			} else {
				t, ok = texturePath(game, texturePrefix+kind+"/"+lower)
			}
			if !ok {
				res.skip(name, "the game has no "+kind+" picture with this name")
				break
			}
			data, err := io.ReadAll(io.LimitReader(f, store.MaxTextureBytes+1))
			if err != nil || len(data) > store.MaxTextureBytes {
				res.skip(name, "the file is too large")
				break
			}
			take(name, t, data)
		case strings.HasSuffix(lower, ".zip") && single == nil:
			zr, err := zip.NewReader(f, fh.Size)
			if err != nil {
				res.skip(name, "not a zip file")
				break
			}
			if !zipEntriesFit(zipEntries, len(zr.File)) {
				res.skip(name, "the zip holds too many files")
				break
			}
			zipEntries += len(zr.File)
			seen := map[string]bool{}
			for _, zf := range zr.File {
				if fatal != nil {
					break
				}
				entry := zf.Name
				base := path.Base(entry)
				// Folders, and the hidden files that zip programs add.
				if zf.FileInfo().IsDir() || strings.HasPrefix(base, ".") || strings.Contains(entry, "__MACOSX/") || !strings.HasSuffix(strings.ToLower(base), ".png") {
					continue
				}
				t, ok := texturePath(game, zipTexturePath(entry))
				if !ok {
					res.skip(base, "not in a block or item folder of the game")
					continue
				}
				if seen[t.Path] {
					res.skip(base, "the zip holds this picture twice")
					continue
				}
				seen[t.Path] = true
				remaining := int64(maxUnzipped) - unzipped
				if !zipPictureFits(zf.UncompressedSize64, unzipped) {
					res.skip(base, "the file is too large")
					continue
				}
				rc, err := zf.Open()
				if err != nil {
					res.skip(base, "the zip is damaged")
					continue
				}
				readLimit := int64(store.MaxTextureBytes + 1)
				if remaining < readLimit {
					readLimit = remaining
				}
				data, err := io.ReadAll(io.LimitReader(rc, readLimit))
				rc.Close()
				unzipped += int64(len(data))
				if err != nil || len(data) > store.MaxTextureBytes {
					res.skip(base, "the file is too large or damaged")
					continue
				}
				take(base, t, data)
			}
		default:
			res.skip(name, "not a PNG file"+map[bool]string{true: "", false: " or a zip"}[single != nil])
		}
		f.Close()
	}
	if fatal != nil {
		if errors.Is(fatal, store.ErrNotFound) {
			s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
			return
		}
		s.log.Error("picture upload failed", "project_id", p.ID, "error", fatal)
		s.renderError(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	if single != nil {
		if len(res.Skipped) > 0 {
			why := res.Skipped[0].Why
			refuse("That file was not used: " + why + ".")
			return
		}
		flash := "texture_saved"
		if res.Saved == 0 {
			flash = "texture_same"
		}
		s.setFlash(w, flash)
		http.Redirect(w, r, projectPath(p.ID)+"/paint?path="+single.Path, http.StatusSeeOther)
		return
	}
	r.URL.RawQuery = "kind=" + kind
	s.renderProject(w, r, http.StatusOK, p, game, "", res)
}

// sizeList is "16, 32, 64 or 128".
func sizeList(t vanilla.Texture) string {
	sides := sizesFor(t)
	var b strings.Builder
	for i, side := range sides {
		switch {
		case i > 0 && i == len(sides)-1:
			b.WriteString(" or ")
		case i > 0:
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(side))
	}
	return b.String()
}

// handleCreatorGuide is the short guide: how a pack works, and how to
// make pictures in the painter or in another program.
func (s *Server) handleCreatorGuide(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "app", "guide", pageData{Title: "How texture packs work", ActiveNav: "creator"})
}
