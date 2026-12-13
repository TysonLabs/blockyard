package web

import (
	"errors"
	"net/http"

	"github.com/TysonLabs/blockyard/internal/store"
)

// gameField is one known setting on the page.
type gameField struct {
	P     *store.Prop
	Value string
	// Closed is true when the setting needs a parent's switch that is off.
	Closed bool
}

type gameGroup struct {
	Title  string
	Fields []gameField
}

type gameView struct {
	S      *store.Server
	Groups []gameGroup
	Extra  string
}

// renderGame shows the game settings page. posted, when not nil, holds
// what the person typed, so a refused form keeps it.
func (s *Server) renderGame(w http.ResponseWriter, r *http.Request, status int, sv *store.Server, posted map[string]string, postedExtra *string, errText string) {
	set, err := s.store.Settings(r.Context())
	if err != nil {
		s.log.Error("settings read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The settings could not be read. Try again.")
		return
	}
	props, err := s.store.ServerProperties(r.Context(), sv.ID)
	if err != nil {
		s.log.Error("game settings read failed", "server_id", sv.ID, "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "The game settings could not be read. Try again.")
		return
	}
	view := gameView{S: sv, Extra: props.ExtraText()}
	if postedExtra != nil {
		view.Extra = *postedExtra
	}
	for _, title := range store.PropGroups {
		g := gameGroup{Title: title}
		for i := range store.PropCatalog {
			p := &store.PropCatalog[i]
			if p.Group != title {
				continue
			}
			f := gameField{P: p, Value: props.Value(p), Closed: !store.GateOpen(p.Gate, set)}
			if v, ok := posted[p.Key]; ok && !f.Closed {
				f.Value = v
			}
			g.Fields = append(g.Fields, f)
		}
		view.Groups = append(view.Groups, g)
	}
	s.render(w, r, status, "app", "game", pageData{Title: sv.Name + ": game settings", ActiveNav: "home", Error: errText, Data: view})
}

func (s *Server) handleGameSettings(w http.ResponseWriter, r *http.Request) {
	if sv := s.liveServer(w, r); sv != nil {
		s.renderGame(w, r, http.StatusOK, sv, nil, nil, "")
	}
}

func (s *Server) handleGameSettingsSave(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	sv := s.liveServer(w, r)
	if sv == nil {
		return
	}
	// Known settings arrive as p.<key>. A checkbox that is off sends
	// nothing, so its hidden twin names it: has.<key>=1.
	known := map[string]string{}
	for i := range store.PropCatalog {
		p := &store.PropCatalog[i]
		vals, sent := r.PostForm["p."+p.Key]
		switch {
		case p.Kind == store.PropBool && r.PostForm.Get("has."+p.Key) == "1":
			if sent && len(vals) == 1 && vals[0] == "true" {
				known[p.Key] = "true"
			} else {
				known[p.Key] = "false"
			}
		case p.Kind != store.PropBool && sent && len(vals) == 1:
			known[p.Key] = vals[0]
		}
	}
	extraText := r.PostForm.Get("extra")
	fail := func(status int, text string) {
		s.renderGame(w, r, status, sv, known, &extraText, text)
	}
	// The store allows 60 lines of at most 64+1+300 bytes: about 22 KiB.
	if len(extraText) > 32<<10 {
		fail(http.StatusUnprocessableEntity, sentence(store.ErrTooManyProps))
		return
	}
	extra, err := store.ParseExtraProps(extraText)
	if err == nil {
		err = s.store.SaveServerProperties(r.Context(), store.ActorOf(st.user), sv.ID, known, extra)
	}
	var pe *store.PropError
	switch {
	case errors.As(err, &pe) && isRefusal(pe.Err):
		text := sentence(pe.Err)
		if pe.Key != "" {
			// The key passed the key grammar or is one of ours.
			text = pe.Key + ": " + text
		}
		fail(http.StatusUnprocessableEntity, text)
		return
	case errors.Is(err, store.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound, "There is no such server.")
		return
	case err != nil:
		s.log.Error("game settings save failed", "server_id", sv.ID, "error", err)
		fail(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "game_saved")
	http.Redirect(w, r, serverPath(sv.ID), http.StatusSeeOther)
}
