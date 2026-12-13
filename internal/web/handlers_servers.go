package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TysonLabs/blockyard/internal/servers"
	"github.com/TysonLabs/blockyard/internal/store"
)

// logTail is how many log lines the server page shows.
const logTail = 200

// memoryChoices are the heap sizes the form offers, in MB.
var memoryChoices = []int{1024, 2048, 3072, 4096, 6144, 8192, 12288, 16384, 24576, 32768}

type serverRow struct {
	S  *store.Server
	St servers.Status
}

type homeView struct {
	Rows      []serverRow
	LoadError bool
	Settings  store.Settings
	Running   int
	// Busy asks the page to reload itself: a server is changing state.
	Busy bool
	// RuntimeDown is set when Docker does not answer.
	RuntimeDown bool
	// ReviewBroken tells a parent that chat review keeps failing.
	ReviewBroken bool
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	view := homeView{}
	set, err := s.store.Settings(r.Context())
	list, err2 := s.store.ListServers(r.Context(), false)
	if err != nil || err2 != nil {
		s.log.Error("home read failed", "settings_error", err, "servers_error", err2)
		view.LoadError = true
		s.render(w, r, http.StatusOK, "app", "home", pageData{Title: "Servers", ActiveNav: "home", Data: view})
		return
	}
	view.Settings = set
	if stateOf(r).user.Role == store.RoleParent {
		// A read that fails here is not worth an error page: the Chat
		// review page shows the same state.
		if rc, err := s.store.ReviewConfig(r.Context()); err == nil {
			view.ReviewBroken = rc.Enabled && rc.Failures >= store.FailuresBeforeAlarm
		}
	}
	for _, sv := range list {
		st := s.mgr.Status(r.Context(), sv)
		view.Rows = append(view.Rows, serverRow{S: sv, St: st})
		view.Busy = view.Busy || st.Busy
		if sv.Desired == store.DesiredRunning {
			view.Running++
		}
		if st.Code == servers.StatusUnknown {
			view.RuntimeDown = true
		}
	}
	if len(list) == 0 {
		view.RuntimeDown = !s.mgr.RuntimeUp(r.Context())
	}
	s.render(w, r, http.StatusOK, "app", "home", pageData{Title: "Servers", ActiveNav: "home", Data: view})
}

type kindOption struct {
	Kind    store.Kind
	Allowed bool
}

// serverForm is the new-server and edit-server form. The fields are the
// typed text, so a refused form shows again as it was.
type serverForm struct {
	ID         int64 // 0 = new
	Name       string
	Kind       string
	Version    string
	MemoryMB   int
	MOTD       string
	Difficulty string
	Mode       string
	MaxPlayers string
	AllowList  string
	Operators  string

	Kinds    []kindOption
	Memories []int
	Running  bool
	Settings store.Settings
}

func (f *serverForm) fill(set store.Settings, current *store.Server) {
	f.Settings = set
	for _, k := range store.Kinds {
		allowed := k.FullChat() || set.AllowPartialChat || (current != nil && current.Kind == k)
		f.Kinds = append(f.Kinds, kindOption{Kind: k, Allowed: allowed})
	}
	for _, m := range memoryChoices {
		if m <= set.MaxMemoryMB || (current != nil && current.MemoryMB == m) {
			f.Memories = append(f.Memories, m)
		}
	}
	if current != nil {
		f.ID = current.ID
		f.Running = current.Desired == store.DesiredRunning
		known := false
		for _, m := range f.Memories {
			known = known || m == current.MemoryMB
		}
		if !known {
			f.Memories = append(f.Memories, current.MemoryMB)
		}
	}
}

func formOf(sv *store.Server) serverForm {
	return serverForm{
		Name: sv.Name, Kind: string(sv.Kind), Version: sv.Version, MemoryMB: sv.MemoryMB, MOTD: sv.MOTD,
		Difficulty: sv.Difficulty, Mode: sv.Mode, MaxPlayers: strconv.Itoa(sv.MaxPlayers),
		AllowList: strings.Join(sv.AllowList, "\n"), Operators: strings.Join(sv.Operators, "\n"),
	}
}

// splitNames splits a typed list on new lines, commas and spaces.
func splitNames(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' || r == ' ' || r == '\t' })
}

// readServerForm reads the posted form. Numbers that do not parse become 0,
// which the store refuses.
func readServerForm(r *http.Request) (serverForm, store.ServerInput) {
	f := serverForm{
		Name: r.PostForm.Get("name"), Kind: r.PostForm.Get("kind"), Version: r.PostForm.Get("version"),
		MOTD: r.PostForm.Get("motd"), Difficulty: r.PostForm.Get("difficulty"), Mode: r.PostForm.Get("mode"),
		MaxPlayers: r.PostForm.Get("max_players"), AllowList: r.PostForm.Get("allow_list"), Operators: r.PostForm.Get("operators"),
	}
	f.MemoryMB, _ = strconv.Atoi(r.PostForm.Get("memory_mb"))
	maxPlayers, _ := strconv.Atoi(strings.TrimSpace(f.MaxPlayers))
	in := store.ServerInput{
		Name: f.Name, Kind: store.Kind(f.Kind), Version: f.Version, MemoryMB: f.MemoryMB, MOTD: f.MOTD,
		Difficulty: f.Difficulty, Mode: f.Mode, MaxPlayers: maxPlayers,
		AllowList: splitNames(f.AllowList), Operators: splitNames(f.Operators),
	}
	return f, in
}

func (s *Server) handleServerNew(w http.ResponseWriter, r *http.Request) {
	set, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Error("settings read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its settings right now. Try again in a moment.")
		return
	}
	f := serverForm{Kind: string(store.KindPaper), Version: "LATEST", MemoryMB: 2048, Difficulty: "normal", Mode: "survival", MaxPlayers: "10"}
	if f.MemoryMB > set.MaxMemoryMB {
		f.MemoryMB = store.MinMemoryMB
	}
	f.fill(set, nil)
	s.render(w, r, http.StatusOK, "app", "server_new", pageData{Title: "New server", ActiveNav: "home", Data: f})
}

func (s *Server) handleServerCreate(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	f, in := readServerForm(r)
	refuse := func(status int, text string) {
		set, err := s.store.Settings(r.Context())
		if err != nil {
			s.log.Error("settings read failed", "error", err)
			s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its settings right now. Try again in a moment.")
			return
		}
		f.fill(set, nil)
		s.render(w, r, status, "app", "server_new", pageData{Title: "New server", ActiveNav: "home", Error: text, Data: f})
	}
	sv, err := s.store.CreateServer(r.Context(), store.ActorOf(st.user), in)
	switch {
	case isRefusal(err):
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("server create failed", "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "server_created")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}

func serverPath(id int64) string { return "/servers/" + strconv.FormatInt(id, 10) }

// pathID parses the {id} path value strictly: digits only, no sign, no
// leading zero.
func pathID(r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}
	return id, true
}

// liveServer loads the server named by {id}, or answers the request (404
// for a missing or deleted one, 503 when the read failed) and returns nil.
func (s *Server) liveServer(w http.ResponseWriter, r *http.Request) *store.Server {
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return nil
	}
	sv, err := s.store.ServerByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return nil
	case err != nil:
		s.log.Error("server read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its database right now. Try again in a moment.")
		return nil
	case sv.Deleted():
		s.renderError(w, r, http.StatusNotFound, "That server was deleted. A parent can restore it from Deleted servers.")
		return nil
	}
	return sv
}

type serverView struct {
	S        *store.Server
	St       servers.Status
	Logs     []string
	LogError bool
	// Address is what a friend types to connect, or "" when no public
	// address is set.
	Address string
	// Addons are on the server; Choices are library entries that fit and
	// are not on it. Loader is "" for a server type without add-ons.
	Addons  []*store.Addon
	Choices []*store.Addon
	Loader  store.Loader
	// Pack is the library pack the server offers, or nil. Packs are the
	// library. PackURL is the link players' games get; when it is empty,
	// PackWhy says what is missing.
	Pack    *store.ServerPack
	Packs   []*store.Pack
	PackURL string
	PackWhy string
	// Join is the server's join page, or nil. JoinURL is its link, or ""
	// with JoinWhy saying what is missing. JoinStale: the server changed
	// since the page was made. JoinAllowed is the parent's switch.
	Join        *store.Join
	JoinURL     string
	JoinWhy     string
	JoinStale   bool
	JoinAllowed bool
}

func (s *Server) renderServer(w http.ResponseWriter, r *http.Request, status int, sv *store.Server, errText string) {
	view := serverView{S: sv, St: s.mgr.Status(r.Context(), sv)}
	if set, err := s.store.Settings(r.Context()); err != nil {
		s.log.Error("settings read failed", "error", err)
	} else if set.PublicHost != "" {
		view.Address = set.PublicHost
		if sv.Port != 25565 {
			view.Address += ":" + strconv.Itoa(sv.Port)
		}
	}
	if view.St.Code != servers.StatusUnknown {
		lines, err := s.mgr.Logs(r.Context(), sv.ID, logTail)
		if err != nil {
			s.log.Warn("server log read failed", "server_id", sv.ID, "error", err)
			view.LogError = true
		}
		view.Logs = lines
	}
	{
		sp, err := s.store.ServerPack(r.Context(), sv.ID)
		lib, err2 := s.store.ListPacks(r.Context(), store.PackApproved)
		set, err3 := s.store.Settings(r.Context())
		if err != nil || err2 != nil || err3 != nil {
			s.log.Error("server pack read failed", "server_id", sv.ID, "error", errors.Join(err, err2, err3))
			s.renderError(w, r, http.StatusServiceUnavailable, "The server's texture pack could not be read. Try again.")
			return
		}
		view.Pack, view.Packs = sp, lib
		j, err := s.store.JoinByServer(r.Context(), sv.ID)
		on, err2 := s.store.ServerAddons(r.Context(), sv.ID)
		if err != nil || err2 != nil {
			s.log.Error("join page read failed", "server_id", sv.ID, "error", errors.Join(err, err2))
			s.renderError(w, r, http.StatusServiceUnavailable, "The server's join page could not be read. Try again.")
			return
		}
		view.Join, view.JoinAllowed = j, set.AllowJoinPages
		if j != nil {
			view.JoinStale = j.Mark != store.JoinMark(sv, on)
			switch view.JoinURL = joinURL(set, j); {
			case !set.AllowJoinPages:
				view.JoinURL, view.JoinWhy = "", "A parent turned join pages off in Settings. The link does not work now."
			case view.JoinURL == "":
				view.JoinWhy = "Friends cannot open the page yet: a parent must set the address for friends and the file port in Settings."
			case s.filesError() != "":
				view.JoinWhy = "Blockyard could not open its file port. A parent can see why in Settings."
			}
		}
		if link := store.PackLinkFor(set, sp); link != nil {
			view.PackURL = link.URL
			if s.filesError() != "" {
				view.PackWhy = "Blockyard could not open its file port. A parent can see why in Settings."
			}
		} else if sp != nil {
			view.PackWhy = "Players do not get this pack yet: a parent must set the address for friends and the file port in Settings."
		}
	}
	if view.Loader = store.LoaderOf(sv.Kind); view.Loader != "" {
		on, err := s.store.ServerAddons(r.Context(), sv.ID)
		lib, err2 := s.store.ListAddons(r.Context())
		if err != nil || err2 != nil {
			s.log.Error("server add-ons read failed", "server_id", sv.ID, "error", errors.Join(err, err2))
			s.renderError(w, r, http.StatusServiceUnavailable, "The server's add-ons could not be read. Try again.")
			return
		}
		view.Addons = on
		have := map[int64]bool{}
		for _, a := range on {
			have[a.ID] = true
		}
		for _, a := range lib {
			if a.Loader == view.Loader && !have[a.ID] {
				view.Choices = append(view.Choices, a)
			}
		}
	}
	s.render(w, r, status, "app", "server", pageData{Title: sv.Name, ActiveNav: "home", Error: errText, Data: view})
}

func (s *Server) handleServer(w http.ResponseWriter, r *http.Request) {
	if sv := s.liveServer(w, r); sv != nil {
		s.renderServer(w, r, http.StatusOK, sv, "")
	}
}

func (s *Server) handleServerEdit(w http.ResponseWriter, r *http.Request) {
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	set, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Error("settings read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its settings right now. Try again in a moment.")
		return
	}
	f := formOf(sv)
	f.fill(set, sv)
	s.render(w, r, http.StatusOK, "app", "server_edit", pageData{Title: "Change " + sv.Name, ActiveNav: "home", Data: f})
}

func (s *Server) handleServerUpdate(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	f, in := readServerForm(r)
	refuse := func(status int, text string) {
		set, err := s.store.Settings(r.Context())
		if err != nil {
			s.log.Error("settings read failed", "error", err)
			s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its settings right now. Try again in a moment.")
			return
		}
		f.fill(set, sv)
		s.render(w, r, status, "app", "server_edit", pageData{Title: "Change " + sv.Name, ActiveNav: "home", Error: text, Data: f})
	}
	_, err := s.store.UpdateServer(r.Context(), store.ActorOf(st.user), sv.ID, in)
	switch {
	case isRefusal(err):
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("server change failed", "server_id", sv.ID, "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "server_saved")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}

// serverAction runs one of the start/stop/restart/delete actions and
// answers the request.
func (s *Server) serverAction(w http.ResponseWriter, r *http.Request, name, flashCode, next string,
	act func(ctx context.Context, actor store.Actor, id int64) error) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	err := act(r.Context(), store.ActorOf(st.user), sv.ID)
	switch {
	case isRefusal(err):
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, sentence(err))
		return
	case err != nil:
		s.log.Error("server action failed", "action", name, "server_id", sv.ID, "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	s.setFlash(w, flashCode)
	if next == "" {
		next = serverPath(sv.ID)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleServerStart(w http.ResponseWriter, r *http.Request) {
	s.serverAction(w, r, "start", "server_starting", "", s.mgr.Start)
}

func (s *Server) handleServerStop(w http.ResponseWriter, r *http.Request) {
	s.serverAction(w, r, "stop", "server_stopping", "", s.mgr.Stop)
}

func (s *Server) handleServerRestart(w http.ResponseWriter, r *http.Request) {
	s.serverAction(w, r, "restart", "server_restarting", "", s.mgr.Restart)
}

func (s *Server) handleServerDelete(w http.ResponseWriter, r *http.Request) {
	s.serverAction(w, r, "delete", "server_deleted", "/", s.mgr.Delete)
}

// ----- parent: settings -----

type settingsView struct {
	S store.Settings
	// Typed numbers, so a refused form shows again as it was.
	MaxServers, MaxRunning, MaxMemoryMB, PortFirst, PortCount, FilesPort string
	PortLast                                                             int
	RuntimeUp                                                            bool
	// FilesError says why the file listener is not on its port, or "".
	FilesError string
}

func settingsViewOf(set store.Settings) settingsView {
	return settingsView{
		S:          set,
		MaxServers: strconv.Itoa(set.MaxServers), MaxRunning: strconv.Itoa(set.MaxRunning),
		MaxMemoryMB: strconv.Itoa(set.MaxMemoryMB), PortFirst: strconv.Itoa(set.PortFirst), PortCount: strconv.Itoa(set.PortCount),
		FilesPort: strconv.Itoa(set.FilesPort),
		PortLast:  set.PortFirst + set.PortCount - 1,
	}
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	set, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Error("settings read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its settings right now. Try again in a moment.")
		return
	}
	view := settingsViewOf(set)
	view.RuntimeUp = s.mgr.RuntimeUp(r.Context())
	view.FilesError = s.filesError()
	s.render(w, r, http.StatusOK, "app", "settings", pageData{Title: "Settings", ActiveNav: "settings", Data: view})
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	get := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
	view := settingsView{
		MaxServers: get("max_servers"), MaxRunning: get("max_running"), MaxMemoryMB: get("max_memory_mb"),
		PortFirst: get("port_first"), PortCount: get("port_count"), FilesPort: get("files_port"),
	}
	if view.FilesPort == "" {
		view.FilesPort = "0"
	}
	next := store.Settings{
		EULAAccepted:       r.PostForm.Get("eula_accepted") == "1",
		AllowPartialChat:   r.PostForm.Get("allow_partial_chat") == "1",
		AllowCommandBlocks: r.PostForm.Get("allow_command_blocks") == "1",
		AllowResourcePacks: r.PostForm.Get("allow_resource_packs") == "1",
		AllowJoinPages:     r.PostForm.Get("allow_join_pages") == "1",
		Image:              get("image"),
		PublicHost:         get("public_host"),
	}
	// A number that does not parse stays 0, which Validate refuses.
	next.MaxServers, _ = strconv.Atoi(view.MaxServers)
	next.MaxRunning, _ = strconv.Atoi(view.MaxRunning)
	next.MaxMemoryMB, _ = strconv.Atoi(view.MaxMemoryMB)
	next.PortFirst, _ = strconv.Atoi(view.PortFirst)
	next.PortCount, _ = strconv.Atoi(view.PortCount)
	// Not a number is -1, which Validate refuses.
	if n, err := strconv.Atoi(view.FilesPort); err == nil {
		next.FilesPort = n
	} else {
		next.FilesPort = -1
	}
	view.S = next
	refuse := func(status int, text string) {
		view.RuntimeUp = s.mgr.RuntimeUp(r.Context())
		s.render(w, r, status, "app", "settings", pageData{Title: "Settings", ActiveNav: "settings", Error: text, Data: view})
	}
	_, err := s.store.SaveSettings(r.Context(), store.ActorOf(st.user), next)
	switch {
	case isRefusal(err):
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("settings save failed", "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	// Move the file listener to the new port. A port that cannot be opened
	// does not undo the save: the settings page says what is wrong.
	if s.files != nil {
		s.files.Apply(next.FilesPort)
	}
	s.setFlash(w, "settings_saved")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// ----- parent: deleted servers -----

type trashView struct {
	Servers   []*store.Server
	LoadError bool
}

func (s *Server) renderTrash(w http.ResponseWriter, r *http.Request, status int, errText string) {
	view := trashView{}
	list, err := s.store.ListServers(r.Context(), true)
	if err != nil {
		s.log.Error("deleted servers list failed", "error", err)
		view.LoadError = true
	}
	view.Servers = list
	s.render(w, r, status, "app", "trash", pageData{Title: "Deleted servers", ActiveNav: "trash", Error: errText, Data: view})
}

func (s *Server) handleTrash(w http.ResponseWriter, r *http.Request) {
	s.renderTrash(w, r, http.StatusOK, "")
}

func (s *Server) trashAction(w http.ResponseWriter, r *http.Request, name, flashCode string,
	act func(ctx context.Context, actor store.Actor, id int64) error) {
	st := stateOf(r)
	id, ok := pathID(r)
	if !ok {
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	}
	err := act(r.Context(), store.ActorOf(st.user), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	case isRefusal(err):
		s.renderTrash(w, r, http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("deleted server action failed", "action", name, "server_id", id, "error", err)
		s.renderTrash(w, r, http.StatusInternalServerError, "That did not work. If the server was still stopping, wait a minute and try again.")
		return
	}
	s.setFlash(w, flashCode)
	http.Redirect(w, r, "/trash", http.StatusSeeOther)
}

func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	s.trashAction(w, r, "restore", "server_restored", s.mgr.Restore)
}

func (s *Server) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	s.trashAction(w, r, "purge", "server_purged", s.mgr.Purge)
}

// filesError says why the public file listener is not listening on its
// port, or "".
func (s *Server) filesError() string {
	if s.files == nil {
		return ""
	}
	if port, err := s.files.State(); err != nil {
		return "Blockyard could not open port " + strconv.Itoa(port) + ". Another program may use it."
	}
	return ""
}

// handleServerPack chooses the library pack a server offers.
func (s *Server) handleServerPack(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	raw := r.PostForm.Get("pack_id")
	packID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || packID < 0 {
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, sentence(store.ErrPackNotInLibrary))
		return
	}
	err = s.store.SetServerPack(r.Context(), store.ActorOf(st.user), sv.ID, packID, r.PostForm.Get("required") == "1")
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	case isRefusal(err):
		s.renderServer(w, r, http.StatusUnprocessableEntity, sv, sentence(err))
		return
	case err != nil:
		s.log.Error("server pack save failed", "server_id", sv.ID, "error", err)
		s.renderServer(w, r, http.StatusInternalServerError, sv, msgSaveFail)
		return
	}
	s.setFlash(w, "server_pack_saved")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}
