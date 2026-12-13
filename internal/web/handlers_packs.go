package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TysonLabs/blockyard/internal/pack"
	"github.com/TysonLabs/blockyard/internal/store"
)

const msgNoPacks = "Texture packs are turned off on this installation."

type packsView struct {
	Library   []*store.Pack
	Pending   []*store.Pack
	Declined  []*store.Pack
	MaxMB     int
	LoadError bool
}

func (s *Server) renderPacks(w http.ResponseWriter, r *http.Request, status int, errText string) {
	ctx := r.Context()
	view := packsView{MaxMB: pack.MaxBytes >> 20}
	var err error
	for _, part := range []struct {
		status string
		into   *[]*store.Pack
	}{{store.PackApproved, &view.Library}, {store.PackPending, &view.Pending}, {store.PackDeclined, &view.Declined}} {
		if *part.into, err = s.store.ListPacks(ctx, part.status); err != nil {
			s.log.Error("packs page read failed", "what", part.status, "error", err)
			view.LoadError = true
		}
	}
	if view.LoadError && status == http.StatusOK {
		status = http.StatusServiceUnavailable
	}
	s.render(w, r, status, "app", "packs", pageData{Title: "Texture packs", ActiveNav: "packs", Error: errText, Data: view})
}

func (s *Server) handlePacks(w http.ResponseWriter, r *http.Request) {
	s.renderPacks(w, r, http.StatusOK, "")
}

// packPath is where a pack's file is. The name is checked hex, never text
// from a request.
func (s *Server) packPath(sha256 string) (string, bool) {
	if s.cfg.PackDir == "" || !store.ValidPackSum(sha256) {
		return "", false
	}
	return filepath.Join(s.cfg.PackDir, sha256+".zip"), true
}

// dropPackFile deletes a stored file that no live pack needs.
func (s *Server) dropPackFile(ctx context.Context, sha256 string) {
	path, ok := s.packPath(sha256)
	if !ok {
		return
	}
	// A client can go away after the database change. File cleanup is still
	// part of that change, so give it a short server-owned lifetime.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	used, err := s.store.PackFileInUse(cleanupCtx, sha256)
	if err != nil || used {
		if err != nil {
			s.log.Error("pack file use check failed", "error", err)
		}
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Error("pack file delete failed", "error", err)
	}
}

// importPackFile installs a completed temporary file and records it while
// holding the same lock used by decisions that can delete pack files.
func (s *Server) importPackFile(ctx context.Context, actor store.Actor, tmpName string, in store.NewPack) (*store.Pack, error) {
	s.packFilesMu.Lock()
	defer s.packFilesMu.Unlock()
	path, ok := s.packPath(in.SHA256)
	if !ok {
		return nil, errors.New("pack file path is not available")
	}
	if err := os.Rename(tmpName, path); err != nil {
		return nil, err
	}
	p, err := s.store.ImportPack(ctx, actor, in)
	if err != nil {
		// The row was not written. Keep the file only if another pack uses it.
		s.dropPackFile(ctx, in.SHA256)
	}
	return p, err
}

// changePack records a decision and, when needed, removes its file under the
// same lock as importPackFile. Without the lock a re-import can install its
// file between the use check and the deletion.
func (s *Server) changePack(ctx context.Context, actor store.Actor, id int64, dropFile bool, act func(context.Context, store.Actor, int64) (*store.Pack, error)) (*store.Pack, error) {
	s.packFilesMu.Lock()
	defer s.packFilesMu.Unlock()
	p, err := act(ctx, actor, id)
	if err == nil && dropFile {
		s.dropPackFile(ctx, p.SHA256)
	}
	return p, err
}

func (s *Server) handlePackImport(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	ctx := r.Context()
	if s.cfg.PackDir == "" {
		s.renderPacks(w, r, http.StatusServiceUnavailable, msgNoPacks)
		return
	}
	refuse := func(text string) { s.renderPacks(w, r, http.StatusUnprocessableEntity, text) }
	if r.MultipartForm == nil || len(r.MultipartForm.File["pack"]) != 1 {
		refuse("Choose one zip file to import.")
		return
	}
	fh := r.MultipartForm.File["pack"][0]
	if fh.Size <= 0 || fh.Size > pack.MaxBytes {
		refuse("The file must be a zip of at most " + strconv.Itoa(pack.MaxBytes>>20) + " MB.")
		return
	}
	f, err := fh.Open()
	if err != nil {
		s.log.Error("pack upload open failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	defer f.Close()
	info, err := pack.Check(f, fh.Size)
	if reason, isBad := pack.IsBad(err); isBad {
		refuse(strings.ToUpper(reason[:1]) + reason[1:] + ".")
		return
	} else if err != nil {
		s.log.Error("pack check failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		s.log.Error("pack upload seek failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	// Copy the file into the pack folder under the name of its checksum.
	// The checksum is of the bytes that were written.
	if err := os.MkdirAll(s.cfg.PackDir, 0o700); err != nil {
		s.log.Error("pack folder create failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	tmp, err := os.CreateTemp(s.cfg.PackDir, "upload-*.part")
	if err != nil {
		s.log.Error("pack temp file failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // gone already after a rename
	sha1Hex, sha256Hex, size, err := pack.Sum(io.TeeReader(io.LimitReader(f, pack.MaxBytes+1), tmp))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil || size != fh.Size {
		s.log.Error("pack copy failed", "error", err, "size", size, "want", fh.Size)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(fh.Filename, "\\", "/")), ".zip")
	}
	p, err := s.importPackFile(ctx, store.ActorOf(st.user), tmpName, store.NewPack{
		Name: name, Description: info.Description, Format: info.Format, MinFormat: info.MinFormat, MaxFormat: info.MaxFormat,
		SHA1: sha1Hex, SHA256: sha256Hex, Size: size, Files: len(info.Entries), MaxBytes: pack.MaxBytes,
	})
	if err != nil {
		if isRefusal(err) {
			refuse(sentence(err))
			return
		}
		s.log.Error("pack import failed", "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	if p.Status == store.PackApproved {
		s.setFlash(w, "pack_imported")
	} else {
		s.setFlash(w, "pack_waiting")
	}
	http.Redirect(w, r, "/packs/"+strconv.FormatInt(p.ID, 10), http.StatusSeeOther)
}

// onePack reads the pack a path names, or answers 404.
func (s *Server) onePack(w http.ResponseWriter, r *http.Request) *store.Pack {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such pack.")
		return nil
	}
	p, err := s.store.PackByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such pack.")
		return nil
	case errors.Is(err, context.Canceled):
		// The browser went on to another page. Nobody reads an answer.
		return nil
	case err != nil:
		s.log.Error("pack read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The pack could not be read. Try again.")
		return nil
	}
	return p
}

// openPack opens the stored file of a live pack.
func (s *Server) openPack(p *store.Pack) (*os.File, int64, error) {
	path, ok := s.packPath(p.SHA256)
	if !ok || !p.Live() {
		return nil, 0, os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil || fi.Size() != p.Size {
		f.Close()
		return nil, 0, errors.New("pack file is not the size that was stored")
	}
	return f, fi.Size(), nil
}

// maxShown is how many pictures and how many other files the pack page
// shows.
const maxShown = 400

type packView struct {
	P       *store.Pack
	Images  []pack.Entry
	Sounds  []pack.Entry
	Others  []pack.Entry
	Hidden  int
	NoFile  bool
	Formats string
}

func (s *Server) handlePack(w http.ResponseWriter, r *http.Request) {
	p := s.onePack(w, r)
	if p == nil {
		return
	}
	view := packView{P: p}
	switch {
	case p.MinFormat > 0 && p.MaxFormat > p.MinFormat:
		view.Formats = strconv.Itoa(p.MinFormat) + " to " + strconv.Itoa(p.MaxFormat)
	case p.Format > 0:
		view.Formats = strconv.Itoa(p.Format)
	default:
		view.Formats = strconv.Itoa(p.MinFormat)
	}
	f, size, err := s.openPack(p)
	if err != nil {
		if p.Live() {
			s.log.Error("pack file open failed", "pack_id", p.ID, "error", err)
			s.renderError(w, r, http.StatusServiceUnavailable, "This pack's file cannot be read right now.")
			return
		}
		view.NoFile = true
	} else {
		defer f.Close()
		info, err := pack.Check(f, size)
		if err != nil {
			s.log.Error("stored pack does not pass the check", "pack_id", p.ID, "error", err)
			view.NoFile = true
		} else {
			for _, e := range info.Entries {
				into := &view.Others
				switch {
				case e.Kind == "image" && e.Size <= pack.MaxPreviewBytes:
					into = &view.Images
				case e.Kind == "sound" && e.Size <= pack.MaxPreviewBytes:
					into = &view.Sounds
				}
				if len(*into) >= maxShown {
					view.Hidden++
					continue
				}
				*into = append(*into, e)
			}
		}
	}
	s.render(w, r, http.StatusOK, "app", "pack", pageData{Title: p.Name, ActiveNav: "packs", Data: view})
}

// handlePackFile serves one picture or sound of a pack for the pack page.
// The bytes are somebody else's: they go out with a fixed type, and the
// browser is told not to guess another one or run anything.
func (s *Server) handlePackFile(w http.ResponseWriter, r *http.Request) {
	p := s.onePack(w, r)
	if p == nil {
		return
	}
	f, size, err := s.openPack(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	data, kind, err := pack.ReadEntry(f, size, r.URL.Query().Get("name"))
	types := map[string]string{"image": "image/png", "sound": "audio/ogg"}
	if err != nil || types[kind] == "" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", types[kind])
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func (s *Server) handlePackDownload(w http.ResponseWriter, r *http.Request) {
	p := s.onePack(w, r)
	if p == nil {
		return
	}
	f, _, err := s.openPack(p)
	if err != nil {
		s.renderError(w, r, http.StatusNotFound, "This pack's file is not kept any more.")
		return
	}
	defer f.Close()
	h := w.Header()
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(uploadTime))
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="pack-`+strconv.FormatInt(p.ID, 10)+`.zip"`)
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, "", time.UnixMilli(p.CreatedAt), f)
}

func (s *Server) packAction(w http.ResponseWriter, r *http.Request, flashCode string, dropFile bool, act func(ctx context.Context, actor store.Actor, id int64) (*store.Pack, error)) {
	st := stateOf(r)
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such pack.")
		return
	}
	_, err := s.changePack(r.Context(), store.ActorOf(st.user), id, dropFile, act)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such pack.")
		return
	case isRefusal(err):
		s.renderPacks(w, r, http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("pack action failed", "id", id, "error", err)
		s.renderPacks(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, flashCode)
	http.Redirect(w, r, "/packs", http.StatusSeeOther)
}

func (s *Server) handlePackApprove(w http.ResponseWriter, r *http.Request) {
	s.packAction(w, r, "pack_approved", false, s.store.ApprovePack)
}

func (s *Server) handlePackDecline(w http.ResponseWriter, r *http.Request) {
	s.packAction(w, r, "pack_declined", true, s.store.DeclinePack)
}

func (s *Server) handlePackRetire(w http.ResponseWriter, r *http.Request) {
	s.packAction(w, r, "pack_retired", true, s.store.RetirePack)
}
