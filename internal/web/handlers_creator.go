package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/TysonLabs/blockyard/internal/pack"
	"github.com/TysonLabs/blockyard/internal/store"
	"github.com/TysonLabs/blockyard/internal/vanilla"
)

// Games gets the game's own textures. *vanilla.Client is the real one.
type Games interface {
	Releases(ctx context.Context, max int) ([]string, error)
	Game(ctx context.Context, version string) (*vanilla.Game, error)
}

const (
	msgNoCreator = "The pack creator is turned off on this installation."
	msgNoGame    = "The game's pictures could not be fetched from Mojang right now. Try again in a moment."
	// maxGameSide is the largest picture of the game that the creator
	// handles. Larger ones are animations or special pictures.
	maxGameSide = 64
	// maxPaintSide is the largest picture a person may make for one of
	// those: the game's size, or 2, 4 or 8 times as fine.
	maxPaintSide = 128
	// gameTime is how long the first fetch of a game file may take.
	gameTime = 10 * time.Minute
)

// gameSentence is what the person reads when a game file cannot be had.
func gameSentence(err error) string {
	switch {
	case errors.Is(err, vanilla.ErrNoVersion):
		return "That is not a Minecraft release."
	case errors.Is(err, vanilla.ErrTooOld):
		return "That Minecraft version is too old for the pack creator."
	}
	return msgNoGame
}

type creatorView struct {
	Projects  []*store.Project
	Versions  []string
	Name      string
	LoadError bool
	NoList    bool
}

func (s *Server) renderCreator(w http.ResponseWriter, r *http.Request, status int, name, errText string) {
	view := creatorView{Name: name}
	var err error
	if view.Projects, err = s.store.ListProjects(r.Context()); err != nil {
		s.log.Error("creator list failed", "error", err)
		view.LoadError = true
		if status == http.StatusOK {
			status = http.StatusServiceUnavailable
		}
	}
	if s.cfg.Games != nil {
		if view.Versions, err = s.cfg.Games.Releases(r.Context(), 40); err != nil {
			s.log.Warn("minecraft version list failed", "error", err)
			view.NoList = true
		}
	}
	s.render(w, r, status, "app", "creator", pageData{Title: "Pack creator", ActiveNav: "creator", Error: errText, Data: view})
}

func (s *Server) handleCreator(w http.ResponseWriter, r *http.Request) {
	s.renderCreator(w, r, http.StatusOK, "", "")
}

func (s *Server) handleCreatorNew(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	name := strings.TrimSpace(r.PostForm.Get("name"))
	version := strings.TrimSpace(r.PostForm.Get("version"))
	if s.cfg.Games == nil || s.cfg.PackDir == "" {
		s.renderCreator(w, r, http.StatusServiceUnavailable, name, msgNoCreator)
		return
	}
	if name == "" || len(name) > 200 {
		s.renderCreator(w, r, http.StatusUnprocessableEntity, name, sentence(store.ErrBadProjectName))
		return
	}
	if !vanilla.ValidVersion(version) {
		s.renderCreator(w, r, http.StatusUnprocessableEntity, name, gameSentence(vanilla.ErrNoVersion))
		return
	}
	// The first pack for a Minecraft version fetches that version's game
	// file, about 40 MB. That takes longer than a page usually may.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(gameTime))
	game, err := s.cfg.Games.Game(r.Context(), version)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, vanilla.ErrNoVersion) || errors.Is(err, vanilla.ErrTooOld) {
			status = http.StatusUnprocessableEntity
		} else {
			s.log.Warn("game file fetch failed", "version", version, "error", err)
		}
		s.renderCreator(w, r, status, name, gameSentence(err))
		return
	}
	p, err := s.store.CreateProject(r.Context(), store.ActorOf(st.user), name, "Made with Blockyard", game.Version, game.Format)
	switch {
	case isRefusal(err):
		s.renderCreator(w, r, http.StatusUnprocessableEntity, name, sentence(err))
		return
	case err != nil:
		s.log.Error("creator create failed", "error", err)
		s.renderCreator(w, r, http.StatusInternalServerError, name, msgSaveFail)
		return
	}
	s.setFlash(w, "creator_made")
	http.Redirect(w, r, projectPath(p.ID), http.StatusSeeOther)
}

func projectPath(id int64) string { return "/creator/" + strconv.FormatInt(id, 10) }

// project reads the project a path names and its game, or answers.
func (s *Server) project(w http.ResponseWriter, r *http.Request) (*store.Project, *vanilla.Game) {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
		return nil, nil
	}
	p, err := s.store.ProjectByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
		return nil, nil
	case errors.Is(err, context.Canceled):
		return nil, nil
	case err != nil:
		s.log.Error("creator read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The pack could not be read. Try again.")
		return nil, nil
	}
	if s.cfg.Games == nil {
		s.renderError(w, r, http.StatusServiceUnavailable, msgNoCreator)
		return nil, nil
	}
	// The game file is on the host after the pack was made. If it was
	// deleted, this fetches it again.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(gameTime))
	game, err := s.cfg.Games.Game(r.Context(), p.Version)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.Warn("game file read failed", "version", p.Version, "error", err)
			s.renderError(w, r, http.StatusBadGateway, gameSentence(err))
		}
		return nil, nil
	}
	return p, game
}

type projectTile struct {
	T       vanilla.Texture
	Painted bool
	// Stamp changes when the picture changes, so the browser shows the
	// new one.
	Stamp int64
}

type projectView struct {
	// Upload is the outcome of an upload that was just made, or nil.
	Upload  *uploadResult
	P       *store.Project
	Kind    string
	Tiles   []projectTile
	Skipped int // pictures the painter does not open
	Blocks  int
	Items   int
}

func paintable(t vanilla.Texture) bool { return t.W == t.H && t.W <= maxGameSide }

// sizesFor lists the sides a person's picture for t may have: the game's
// own, and 2, 4 and 8 times as fine, up to maxPaintSide. Packs with finer
// pictures ("32x", "64x") are common; the game scales each picture to its
// block.
func sizesFor(t vanilla.Texture) []int {
	var out []int
	for k := 1; k <= 8 && t.W*k <= maxPaintSide; k *= 2 {
		out = append(out, t.W*k)
	}
	return out
}

func sizeOK(t vanilla.Texture, w, h int) bool {
	if w != h {
		return false
	}
	for _, side := range sizesFor(t) {
		if side == w {
			return true
		}
	}
	return false
}

// Outcomes of takePicture.
const (
	tookSaved = "saved" // stored as the person's picture
	tookSame  = "same"  // the game's own picture: nothing to store
	tookReset = "reset" // the game's own picture, and a painted one was dropped
	tookKept  = "kept"  // the person's picture as it is stored already
)

// errPictureSize: the picture is a PNG, but not of a size this texture takes.
var errPictureSize = errors.New("picture size")

// takePicture stores a PNG a person made (in the painter or in another
// program) as the project's picture for t. The bytes are decoded and
// written again; what is stored is a picture that Blockyard made.
// wasPainted says whether the project has a picture for t now. Errors:
// store.ErrBadTexture (not a PNG), errPictureSize, the store's own.
func (s *Server) takePicture(ctx context.Context, p *store.Project, game *vanilla.Game, t vanilla.Texture, data []byte, wasPainted bool) (string, error) {
	w, h, err := pack.PNGSize(data)
	if err != nil {
		return "", store.ErrBadTexture
	}
	if !sizeOK(t, w, h) {
		return "", errPictureSize
	}
	clean, err := pack.CleanPNG(data, w, h)
	if err != nil {
		return "", store.ErrBadTexture
	}
	// A picture that is the game's own again is not a painted picture.
	if w == t.W {
		if orig, err := game.Read(t.Path); err == nil {
			if same, err := pack.CleanPNG(orig, t.W, t.H); err == nil && bytes.Equal(same, clean) {
				if !wasPainted {
					return tookSame, nil
				}
				if err := s.store.ResetTexture(ctx, p.ID, t.Path); err != nil {
					return "", err
				}
				return tookReset, nil
			}
		}
	}
	if wasPainted {
		if have, err := s.store.Texture(ctx, p.ID, t.Path); err == nil && bytes.Equal(have, clean) {
			return tookKept, nil
		}
	}
	if err := s.store.SaveTexture(ctx, p.ID, t.Path, clean); err != nil {
		return "", err
	}
	return tookSaved, nil
}

// sizeSentence says which sizes a picture for t may have.
func sizeSentence(t vanilla.Texture) string {
	var parts []string
	for _, side := range sizesFor(t) {
		parts = append(parts, strconv.Itoa(side)+" by "+strconv.Itoa(side))
	}
	return "The picture must be square: " + strings.Join(parts, ", ") + " pixels."
}

func (s *Server) handleProject(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	s.renderProject(w, r, http.StatusOK, p, game, "")
}

func (s *Server) renderProject(w http.ResponseWriter, r *http.Request, status int, p *store.Project, game *vanilla.Game, errText string, upload ...*uploadResult) {
	painted, err := s.store.Painted(r.Context(), p.ID, false)
	if err != nil {
		s.log.Error("painted list failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The pack could not be read. Try again.")
		return
	}
	stamps := map[string]int64{}
	for _, t := range painted {
		stamps[t.Path] = t.UpdatedAt
	}
	view := projectView{P: p, Kind: "block"}
	if len(upload) == 1 {
		view.Upload = upload[0]
		// The count on the page is of after the upload.
		if fresh, err := s.store.ProjectByID(r.Context(), p.ID); err == nil {
			view.P = fresh
		}
	}
	if r.URL.Query().Get("kind") == "item" {
		view.Kind = "item"
	}
	for _, t := range game.Textures {
		if !paintable(t) {
			if t.Kind == view.Kind {
				view.Skipped++
			}
			continue
		}
		if t.Kind == "block" {
			view.Blocks++
		} else {
			view.Items++
		}
		if t.Kind == view.Kind {
			stamp, isPainted := stamps[t.Path]
			view.Tiles = append(view.Tiles, projectTile{T: t, Painted: isPainted, Stamp: stamp})
		}
	}
	s.render(w, r, status, "app", "project", pageData{Title: p.Name, ActiveNav: "creator", Error: errText, Data: view})
}

// texturePath reads and checks the path of a picture from a request: it
// must be a picture of this game that the painter opens.
func texturePath(game *vanilla.Game, raw string) (vanilla.Texture, bool) {
	if !vanilla.ValidTexture(raw) {
		return vanilla.Texture{}, false
	}
	t, ok := game.Find(raw)
	return t, ok && paintable(t)
}

// handleProjectTexture serves one picture of a project: the painted one,
// or the game's own (also with orig=1).
func (s *Server) handleProjectTexture(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	t, ok := texturePath(game, r.URL.Query().Get("path"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	var data []byte
	var err error
	if r.URL.Query().Get("orig") != "1" {
		data, err = s.store.Texture(r.Context(), p.ID, t.Path)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			if !errors.Is(err, context.Canceled) {
				s.log.Error("texture read failed", "error", err)
			}
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
	}
	if data == nil {
		if data, err = game.Read(t.Path); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	// A painted picture has its own address (v=), so the browser may keep
	// what it got: a pack's page shows about a thousand of these.
	h.Set("Cache-Control", "private, max-age=3600")
	if r.URL.Query().Get("dl") == "1" {
		// A download to edit in another program, under the name the game
		// knows the picture by. The name is letters, digits and _ only.
		h.Set("Content-Disposition", `attachment; filename="`+t.Name+`.png"`)
		h.Set("Cache-Control", "no-store")
	}
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

type paintView struct {
	P       *store.Project
	T       vanilla.Texture
	Painted bool
	Stamp   int64
	// Side is the side of the picture as it is now: the game's, or the
	// finer one of the person's picture.
	Side int
	// Sizes are the sides the picture may have.
	Sizes []int
}

func (s *Server) handlePaint(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	t, ok := texturePath(game, r.URL.Query().Get("path"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "The game has no such picture, or the painter cannot open it.")
		return
	}
	s.renderPaint(w, r, http.StatusOK, p, t, "")
}

func (s *Server) renderPaint(w http.ResponseWriter, r *http.Request, status int, p *store.Project, t vanilla.Texture, errText string) {
	view := paintView{P: p, T: t, Stamp: s.now().UnixMilli(), Side: t.W, Sizes: sizesFor(t)}
	if data, err := s.store.Texture(r.Context(), p.ID, t.Path); err == nil {
		view.Painted = true
		if w, h, err := pack.PNGSize(data); err == nil && sizeOK(t, w, h) {
			view.Side = w
		}
	}
	s.render(w, r, status, "app", "paint", pageData{Title: t.Name, ActiveNav: "creator", Error: errText, Data: view})
}

const dataURLPrefix = "data:image/png;base64,"

func (s *Server) handlePaintSave(w http.ResponseWriter, r *http.Request) {
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	t, ok := texturePath(game, r.PostForm.Get("path"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "The game has no such picture, or the painter cannot open it.")
		return
	}
	back := projectPath(p.ID) + "?kind=" + t.Kind + "#" + t.Name
	if r.PostForm.Get("reset") == "1" {
		if err := s.store.ResetTexture(r.Context(), p.ID, t.Path); err != nil {
			s.log.Error("texture reset failed", "error", err)
			s.renderPaint(w, r, http.StatusInternalServerError, p, t, msgSaveFail)
			return
		}
		s.setFlash(w, "texture_reset")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	// The painter sends the picture as a data URL. It is decoded and
	// written again here; the browser's bytes are not kept.
	raw, isPNG := strings.CutPrefix(r.PostForm.Get("png"), dataURLPrefix)
	sent, err := base64.StdEncoding.DecodeString(raw)
	if !isPNG || err != nil {
		s.renderPaint(w, r, http.StatusUnprocessableEntity, p, t, sentence(store.ErrBadTexture))
		return
	}
	_, perr := s.store.Texture(r.Context(), p.ID, t.Path)
	took, err := s.takePicture(r.Context(), p, game, t, sent, perr == nil)
	switch {
	case errors.Is(err, errPictureSize):
		s.renderPaint(w, r, http.StatusUnprocessableEntity, p, t, sizeSentence(t))
		return
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
		return
	case isRefusal(err):
		s.renderPaint(w, r, http.StatusUnprocessableEntity, p, t, sentence(err))
		return
	case err != nil:
		s.log.Error("texture save failed", "error", err)
		s.renderPaint(w, r, http.StatusInternalServerError, p, t, msgSaveFail)
		return
	}
	if took == tookKept {
		took = tookSame
	}
	s.setFlash(w, "texture_"+took)
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// handleProjectBuild makes a library pack from a project's pictures.
func (s *Server) handleProjectBuild(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	p, game := s.project(w, r)
	if p == nil {
		return
	}
	ctx := r.Context()
	fail := func(status int, text string) { s.renderProject(w, r, status, p, game, text) }
	if s.cfg.PackDir == "" {
		fail(http.StatusServiceUnavailable, msgNoPacks)
		return
	}
	painted, err := s.store.Painted(ctx, p.ID, true)
	if err != nil {
		s.log.Error("painted read failed", "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	var files []pack.BuildFile
	for _, t := range painted {
		// Only pictures the game of this version has go in the pack.
		if _, ok := texturePath(game, t.Path); ok {
			files = append(files, pack.BuildFile{Path: t.Path, PNG: t.PNG})
		}
	}
	if len(files) == 0 {
		fail(http.StatusUnprocessableEntity, sentence(store.ErrNothingPainted))
		return
	}
	data, err := pack.Build(p.Name, game.Format, files)
	if err != nil {
		s.log.Error("pack build failed", "project_id", p.ID, "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	// A built pack goes through the same check as an imported one.
	info, err := pack.Check(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		s.log.Error("built pack does not pass the check", "project_id", p.ID, "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	sha1Hex, sha256Hex, size, err := pack.Sum(bytes.NewReader(data))
	if err != nil {
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	if err := os.MkdirAll(s.cfg.PackDir, 0o700); err != nil {
		s.log.Error("pack folder create failed", "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	tmp, err := os.CreateTemp(s.cfg.PackDir, "build-*.part")
	if err != nil {
		s.log.Error("pack temp file failed", "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // gone already after a rename
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		s.log.Error("pack write failed", "error", werr)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	built, err := s.recordBuild(ctx, store.ActorOf(st.user), p.ID, tmpName, store.NewPack{
		Name: p.Name, Description: info.Description, Format: info.Format, MinFormat: info.MinFormat, MaxFormat: info.MaxFormat,
		SHA1: sha1Hex, SHA256: sha256Hex, Size: size, Files: len(info.Entries), MaxBytes: pack.MaxBytes,
	})
	switch {
	case errors.Is(err, store.ErrPackExists):
		fail(http.StatusUnprocessableEntity, "Nothing changed since the last build. That pack is in the library already.")
		return
	case isRefusal(err):
		fail(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("pack build record failed", "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "creator_built")
	http.Redirect(w, r, "/packs/"+strconv.FormatInt(built.ID, 10), http.StatusSeeOther)
}

// recordBuild installs a built pack's file and records it, under the lock
// that keeps pack rows and pack files in step. The last build's file is
// deleted when no pack needs it.
func (s *Server) recordBuild(ctx context.Context, actor store.Actor, projectID int64, tmpName string, in store.NewPack) (*store.Pack, error) {
	s.packFilesMu.Lock()
	defer s.packFilesMu.Unlock()
	path, ok := s.packPath(in.SHA256)
	if !ok {
		return nil, errors.New("pack file path is not available")
	}
	if err := os.Rename(tmpName, path); err != nil {
		return nil, err
	}
	p, oldFile, err := s.store.RecordBuild(ctx, actor, projectID, in)
	if err != nil {
		// The row was not written. Keep the file only if a pack is it.
		s.dropPackFile(ctx, in.SHA256)
		return nil, err
	}
	if oldFile != "" && oldFile != in.SHA256 {
		s.dropPackFile(ctx, oldFile)
	}
	return p, nil
}

func (s *Server) handleProjectDelete(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
		return
	}
	err := s.store.DeleteProject(r.Context(), store.ActorOf(st.user), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such pack in the creator.")
		return
	case err != nil:
		s.log.Error("creator delete failed", "error", err)
		s.renderCreator(w, r, http.StatusInternalServerError, "", msgSaveFail)
		return
	}
	s.setFlash(w, "creator_deleted")
	http.Redirect(w, r, "/creator", http.StatusSeeOther)
}
