package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TysonLabs/blockyard/internal/modrinth"
	"github.com/TysonLabs/blockyard/internal/store"
)

// Catalogue is the public add-on catalogue. *modrinth.Client is the real one.
type Catalogue interface {
	Search(ctx context.Context, query, loader, gameVersion string) ([]modrinth.Project, error)
	ProjectByID(ctx context.Context, id string) (*modrinth.Project, error)
	Versions(ctx context.Context, projectID, loader, gameVersion string) ([]modrinth.Version, error)
	VersionByID(ctx context.Context, id string) (*modrinth.Version, error)
	Download(ctx context.Context, rawURL, dir, wantSHA512 string, wantSize, maxSize int64) (string, error)
}

// catalogueGate bounds how often Blockyard asks the catalogue, whoever
// clicks: the catalogue is somebody else's service.
type catalogueGate struct {
	mu    sync.Mutex
	calls []time.Time
}

const (
	gateWindow = time.Minute
	gateCalls  = 40
)

func (g *catalogueGate) allow(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	keep := g.calls[:0]
	for _, t := range g.calls {
		if now.Sub(t) < gateWindow {
			keep = append(keep, t)
		}
	}
	g.calls = keep
	if len(g.calls) >= gateCalls {
		return false
	}
	g.calls = append(g.calls, now)
	return true
}

const (
	msgCatalogueDown = "The add-on catalogue (Modrinth) is not answering. Try again in a minute."
	msgCatalogueBusy = "Too many catalogue searches in a short time. Wait a minute."
	msgNoCatalogue   = "This Blockyard has no connection to the add-on catalogue."
)

type addonsView struct {
	Library   []*store.Addon
	Pending   []*store.AddonRequest
	Decided   []*store.AddonRequest
	LoadError bool
}

func (s *Server) renderAddons(w http.ResponseWriter, r *http.Request, status int, errText string) {
	ctx := r.Context()
	var view addonsView
	var err error
	fail := func(what string, err error) {
		s.log.Error("add-ons page read failed", "what", what, "error", err)
		view.LoadError = true
	}
	if view.Library, err = s.store.ListAddons(ctx); err != nil {
		fail("library", err)
	}
	if view.Pending, err = s.store.ListAddonRequests(ctx, true); err != nil {
		fail("pending", err)
	}
	if view.Decided, err = s.store.ListAddonRequests(ctx, false); err != nil {
		fail("decided", err)
	}
	if view.LoadError && status == http.StatusOK {
		status = http.StatusServiceUnavailable
	}
	s.render(w, r, status, "app", "addons", pageData{Title: "Add-ons", ActiveNav: "addons", Error: errText, Data: view})
}

func (s *Server) handleAddons(w http.ResponseWriter, r *http.Request) {
	s.renderAddons(w, r, http.StatusOK, "")
}

type findView struct {
	Query    string
	Loader   string
	Version  string
	Searched bool
	Hits     []modrinth.Project
	// For one project.
	Project  *modrinth.Project
	Versions []modrinth.Version
	Reason   string
}

// findParams reads the loader and the Minecraft version of a catalogue
// page. ok is false, and the request is answered, when one is not valid.
func (s *Server) findParams(w http.ResponseWriter, r *http.Request) (loader, version string, ok bool) {
	q := r.URL.Query()
	loader = q.Get("loader")
	if loader == "" {
		loader = string(store.LoaderPaper)
	}
	version = strings.TrimSpace(q.Get("version"))
	if !store.Loader(loader).Valid() || len(version) > 12 {
		s.renderError(w, r, http.StatusBadRequest, "That search is not valid.")
		return "", "", false
	}
	return loader, version, true
}

// catalogue runs one catalogue call behind the gate. It answers the
// request and returns false when the call could not be made or failed.
func (s *Server) catalogue(w http.ResponseWriter, r *http.Request, view findView, call func(c Catalogue) error) bool {
	page := "addons_find"
	show := func(status int, text string) {
		s.render(w, r, status, "app", page, pageData{Title: "Find an add-on", ActiveNav: "addons", Error: text, Data: view})
	}
	if s.cfg.Catalogue == nil {
		show(http.StatusServiceUnavailable, msgNoCatalogue)
		return false
	}
	if !s.gate.allow(time.Now()) {
		show(http.StatusTooManyRequests, msgCatalogueBusy)
		return false
	}
	err := call(s.cfg.Catalogue)
	switch {
	case err == nil:
		return true
	case errors.Is(err, modrinth.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "The catalogue has no such add-on.")
	case errors.Is(err, modrinth.ErrBadInput):
		s.renderError(w, r, http.StatusBadRequest, "That search is not valid.")
	default:
		s.log.Warn("add-on catalogue call failed", "error", err)
		show(http.StatusBadGateway, msgCatalogueDown)
	}
	return false
}

func (s *Server) handleAddonFind(w http.ResponseWriter, r *http.Request) {
	loader, version, ok := s.findParams(w, r)
	if !ok {
		return
	}
	view := findView{Loader: loader, Version: version, Query: strings.TrimSpace(r.URL.Query().Get("q"))}
	if len(view.Query) > 100 {
		s.renderError(w, r, http.StatusBadRequest, "That search is not valid.")
		return
	}
	if _, searched := r.URL.Query()["q"]; searched {
		view.Searched = true
		if !s.catalogue(w, r, view, func(c Catalogue) (err error) {
			view.Hits, err = c.Search(r.Context(), view.Query, loader, version)
			return err
		}) {
			return
		}
	}
	s.render(w, r, http.StatusOK, "app", "addons_find", pageData{Title: "Find an add-on", ActiveNav: "addons", Data: view})
}

func (s *Server) renderAddonProject(w http.ResponseWriter, r *http.Request, status int, projectID, loader, version, reason, errText string) {
	view := findView{Loader: loader, Version: version, Reason: reason}
	if !s.catalogue(w, r, view, func(c Catalogue) (err error) {
		view.Project, err = c.ProjectByID(r.Context(), projectID)
		return err
	}) {
		return
	}
	if !s.catalogue(w, r, view, func(c Catalogue) (err error) {
		view.Versions, err = c.Versions(r.Context(), projectID, loader, version)
		return err
	}) {
		return
	}
	s.render(w, r, status, "app", "addons_project", pageData{Title: view.Project.Title, ActiveNav: "addons", Error: errText, Data: view})
}

func (s *Server) handleAddonProject(w http.ResponseWriter, r *http.Request) {
	loader, version, ok := s.findParams(w, r)
	if !ok {
		return
	}
	id := r.PathValue("project")
	if !store.ValidModrinthID(id) {
		s.renderError(w, r, http.StatusNotFound, "The catalogue has no such add-on.")
		return
	}
	s.renderAddonProject(w, r, http.StatusOK, id, loader, version, "", "")
}

// handleAddonRequest records a request for one version. The browser names
// only the version, the loader and the reason. Every fact about the file
// comes from the catalogue's own answer.
func (s *Server) handleAddonRequest(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	versionID := r.PostFormValue("version_id")
	loader := store.Loader(r.PostFormValue("loader"))
	reason := r.PostFormValue("reason")
	if !store.ValidModrinthID(versionID) || !loader.Valid() {
		s.renderError(w, r, http.StatusBadRequest, "That request is not valid.")
		return
	}
	var v *modrinth.Version
	var p *modrinth.Project
	if !s.catalogue(w, r, findView{Loader: string(loader)}, func(c Catalogue) (err error) {
		v, err = c.VersionByID(r.Context(), versionID)
		return err
	}) {
		return
	}
	if !s.catalogue(w, r, findView{Loader: string(loader)}, func(c Catalogue) (err error) {
		p, err = c.ProjectByID(r.Context(), v.ProjectID)
		return err
	}) {
		return
	}
	fits := false
	for _, l := range v.Loaders {
		fits = fits || l == string(loader)
	}
	if !fits {
		s.renderError(w, r, http.StatusBadRequest, "That version is not made for that type of server.")
		return
	}
	_, err := s.store.RequestAddon(r.Context(), store.ActorOf(st.user), store.NewAddonRequest{
		AddonFile: store.AddonFile{
			ProjectID: v.ProjectID, VersionID: v.ID, Slug: p.Slug, Title: p.Title, License: p.License,
			VersionNumber: v.VersionNumber, Loader: loader, GameVersions: v.GameVersions,
			Filename: v.Filename, SHA512: v.SHA512, Size: v.Size,
		},
		Summary: p.Description, Downloads: p.Downloads, URL: v.URL, Reason: reason,
	})
	switch {
	case isRefusal(err):
		s.renderAddonProject(w, r, http.StatusUnprocessableEntity, v.ProjectID, string(loader), "", reason, sentence(err))
		return
	case err != nil:
		s.log.Error("add-on request failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "addon_requested")
	http.Redirect(w, r, "/addons", http.StatusSeeOther)
}

func (s *Server) handleAddonApprove(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such request.")
		return
	}
	req, err := s.store.AddonRequestByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such request.")
		return
	case err != nil:
		s.log.Error("add-on request read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The request could not be read. Try again.")
		return
	case req.Status != "pending":
		s.renderAddons(w, r, http.StatusUnprocessableEntity, sentence(store.ErrNotPending))
		return
	}
	if s.cfg.Catalogue == nil || s.cfg.AddonDir == "" {
		s.renderAddons(w, r, http.StatusServiceUnavailable, msgNoCatalogue)
		return
	}
	// Fetch the exact file that was asked for. It is kept only when its
	// size and checksum are the ones in the request.
	path, err := s.cfg.Catalogue.Download(r.Context(), req.URL, s.cfg.AddonDir, req.SHA512, req.Size, store.MaxAddonBytes)
	switch {
	case errors.Is(err, modrinth.ErrBadFile):
		s.renderAddons(w, r, http.StatusBadGateway, "The file the catalogue sent is not the one that was asked for. Nothing was added. Decline this request.")
		return
	case err != nil:
		s.log.Warn("add-on download failed", "request_id", id, "error", err)
		s.renderAddons(w, r, http.StatusBadGateway, msgCatalogueDown)
		return
	}
	sum, size, err := modrinth.FileSum(path)
	if err != nil {
		s.log.Error("add-on file check failed", "error", err)
		s.renderAddons(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	_, err = s.store.ApproveAddonRequest(r.Context(), store.ActorOf(st.user), id, sum, size)
	switch {
	case isRefusal(err):
		s.renderAddons(w, r, http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("add-on approve failed", "error", err)
		s.renderAddons(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "addon_approved")
	http.Redirect(w, r, "/addons", http.StatusSeeOther)
}

// libraryAction runs a parent's change on a request or a library entry.
func (s *Server) libraryAction(w http.ResponseWriter, r *http.Request, what, flashCode string, act func(ctx context.Context, actor store.Actor, id int64) error) {
	st := stateOf(r)
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such "+what+".")
		return
	}
	err := act(r.Context(), store.ActorOf(st.user), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such "+what+".")
		return
	case isRefusal(err):
		s.renderAddons(w, r, http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("library action failed", "what", what, "id", id, "error", err)
		s.renderAddons(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, flashCode)
	http.Redirect(w, r, "/addons", http.StatusSeeOther)
}

func (s *Server) handleAddonDecline(w http.ResponseWriter, r *http.Request) {
	s.libraryAction(w, r, "request", "addon_declined", s.store.DeclineAddonRequest)
}

func (s *Server) handleAddonRetire(w http.ResponseWriter, r *http.Request) {
	s.libraryAction(w, r, "add-on", "addon_retired", s.store.RetireAddon)
}

func (s *Server) handleServerAddonAdd(w http.ResponseWriter, r *http.Request) {
	addonID, err := strconv.ParseInt(r.PostFormValue("addon_id"), 10, 64)
	if err != nil || addonID <= 0 {
		s.renderError(w, r, http.StatusBadRequest, "Choose an add-on from the list.")
		return
	}
	s.serverAction(w, r, "addon add", "server_addon_added", "", func(ctx context.Context, actor store.Actor, id int64) error {
		err := s.store.AddServerAddon(ctx, actor, id, addonID)
		if errors.Is(err, store.ErrNotFound) {
			return store.ErrAddonRetired
		}
		return err
	})
}

func (s *Server) handleServerAddonRemove(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("addon")
	addonID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || addonID <= 0 || strconv.FormatInt(addonID, 10) != raw {
		s.renderError(w, r, http.StatusNotFound, "There is no such add-on.")
		return
	}
	s.serverAction(w, r, "addon remove", "server_addon_removed", "", func(ctx context.Context, actor store.Actor, id int64) error {
		return s.store.RemoveServerAddon(ctx, actor, id, addonID)
	})
}
