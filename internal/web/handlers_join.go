package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TysonLabs/blockyard/internal/modrinth"
	"github.com/TysonLabs/blockyard/internal/mrpack"
	"github.com/TysonLabs/blockyard/internal/store"
)

// Loaders says which Fabric loader version is current.
// *fabricmeta.Client is the real one.
type Loaders interface {
	LatestLoader(ctx context.Context) (string, error)
}

// joinURL is the address of a join page, or "" when the address for
// friends or the file port is not set.
func joinURL(set store.Settings, j *store.Join) string {
	if j == nil || set.PublicHost == "" || set.FilesPort == 0 {
		return ""
	}
	return "http://" + set.PublicHost + ":" + strconv.Itoa(set.FilesPort) + "/j/" + j.PublicID
}

// errJoin is a reason a join page cannot be made that the person can read.
type errJoin string

func (e errJoin) Error() string { return string(e) }

// buildJoin collects what a server's join page says and makes the modpack
// file. Everything a friend later downloads is made here, in the portal,
// for a signed-in person: the public listener only hands it out.
func (s *Server) buildJoin(ctx context.Context, sv *store.Server) (store.JoinDoc, []byte, string, error) {
	var doc store.JoinDoc
	addons, err := s.store.ServerAddons(ctx, sv.ID)
	if err != nil {
		return doc, nil, "", err
	}
	mark := store.JoinMark(sv, addons)
	// Only a Fabric server has mods that a player's game needs. Plugins of
	// a Paper server run on the server alone.
	if sv.Kind != store.KindFabric || len(addons) == 0 {
		return doc, nil, mark, nil
	}
	if s.cfg.Catalogue == nil {
		return doc, nil, "", errJoin(msgNoCatalogue)
	}
	// One publication counts once against the limit on catalogue questions,
	// however many mods the server has: a limit per question would make a
	// server with many mods impossible to publish.
	if !s.gate.allow(time.Now()) {
		return doc, nil, "", errJoin(msgCatalogueBusy)
	}
	var files []mrpack.File
	for _, a := range addons {
		p, err := s.cfg.Catalogue.ProjectByID(ctx, a.ProjectID)
		if err != nil {
			return doc, nil, "", joinCatalogueErr(err, a)
		}
		if p.ClientSide == "unsupported" {
			doc.ServerOnly++
			continue
		}
		v, err := s.cfg.Catalogue.VersionByID(ctx, a.VersionID)
		if err != nil {
			return doc, nil, "", joinCatalogueErr(err, a)
		}
		// The link must lead to the exact file a parent approved.
		if v.SHA512 != a.SHA512 || v.Size != a.Size || v.SHA1 == "" {
			return doc, nil, "", errJoin("The catalogue no longer offers the approved file of " + a.Title + ". Take the mod off the server or approve its present version.")
		}
		optional := p.ClientSide == "optional"
		files = append(files, mrpack.File{Name: a.Filename, SHA1: v.SHA1, SHA512: a.SHA512, URL: v.URL, Size: a.Size, Optional: optional})
		doc.Mods = append(doc.Mods, store.JoinMod{Title: a.Title, Version: a.VersionNumber, Slug: a.Slug, Optional: optional})
	}
	// Without a fixed Minecraft version there is no modpack file: the page
	// lists the mods instead.
	if len(files) == 0 || sv.Version == "LATEST" || s.cfg.Loaders == nil {
		return doc, nil, mark, nil
	}
	loader, err := s.cfg.Loaders.LatestLoader(ctx)
	if err != nil {
		s.log.Warn("fabric loader list failed", "error", err)
		return doc, nil, "", errJoin("The list of Fabric versions could not be fetched right now. Try again in a minute.")
	}
	data, err := mrpack.Build(sv.Name, s.now().UTC().Format("2006.01.02-150405"), sv.Version, loader, files)
	if err != nil {
		s.log.Error("modpack build failed", "server_id", sv.ID, "error", err)
		return doc, nil, "", errJoin("The modpack file could not be made from this server's mods.")
	}
	doc.Loader = loader
	return doc, data, mark, nil
}

func joinCatalogueErr(err error, a *store.Addon) error {
	if errors.Is(err, modrinth.ErrNotFound) {
		return errJoin("The catalogue no longer has " + a.Title + ". Take the mod off the server, then publish again.")
	}
	return errJoin(msgCatalogueDown)
}

// handleServerJoin publishes or renews a server's join page.
func (s *Server) handleServerJoin(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	// Read the switch first: nothing is asked of the catalogue for a page
	// that may not exist.
	set, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Error("settings read failed", "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	if !set.AllowJoinPages {
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, sentence(store.ErrJoinPagesOff))
		return
	}
	doc, data, mark, err := s.buildJoin(r.Context(), sv)
	var reason errJoin
	switch {
	case errors.As(err, &reason):
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, string(reason))
		return
	case err != nil:
		s.log.Error("join page build failed", "server_id", sv.ID, "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	_, err = s.store.PublishJoin(r.Context(), store.ActorOf(st.user), sv.ID, doc, data, mark)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	case isRefusal(err):
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, sentence(err))
		return
	case err != nil:
		s.log.Error("join page save failed", "server_id", sv.ID, "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	s.setFlash(w, "join_published")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}

// handleServerJoinOff takes a server's join page away.
func (s *Server) handleServerJoinOff(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	err := s.store.UnpublishJoin(r.Context(), store.ActorOf(st.user), sv.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	case err != nil:
		s.log.Error("join page remove failed", "server_id", sv.ID, "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	s.setFlash(w, "join_removed")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}
