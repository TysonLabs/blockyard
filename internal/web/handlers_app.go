package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/TysonLabs/blockyard/internal/auth"
	"github.com/TysonLabs/blockyard/internal/store"
)

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "app", "home", pageData{Title: "Home", ActiveNav: "home"})
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "app", "account", pageData{Title: "Your account", ActiveNav: "account"})
}

func (s *Server) handleAccountPassword(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	refuse := func(status int, text string) {
		s.render(w, r, status, "app", "account", pageData{Title: "Your account", ActiveNav: "account", Error: text})
	}
	// A signed-in browser left open must not be enough to take the account
	// over, so the current password is checked, under the same throttle as
	// sign-in.
	addr := clientAddr(r)
	if !s.throttle.Allow(st.user.Username, addr) {
		refuse(http.StatusTooManyRequests, msgThrottled)
		return
	}
	ok, err := auth.VerifyPassword(st.user.PasswordHash, r.PostForm.Get("current_password"))
	if err != nil {
		s.log.Error("stored password hash is unreadable", "user_id", st.user.ID)
	}
	if err != nil || !ok {
		s.throttle.Fail(st.user.Username, addr)
		refuse(http.StatusUnprocessableEntity, "Your current password is not correct.")
		return
	}
	s.throttle.Succeed(st.user.Username, addr)
	pw := r.PostForm.Get("password")
	if pw != r.PostForm.Get("password_confirm") {
		refuse(http.StatusUnprocessableEntity, "The two new passwords do not match.")
		return
	}
	hash, err := s.cfg.HashParams.Hash(pw)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	}
	if err := s.store.SetPassword(r.Context(), store.ActorOf(st.user), st.user.ID, hash, st.sess.TokenHash); errors.Is(err, store.ErrNotFound) {
		s.clearCookie(w, sessionCookie)
		s.renderError(w, r, http.StatusUnauthorized, "Your session has ended. Sign in again.")
		return
	} else if err != nil {
		s.log.Error("password change failed", "user_id", st.user.ID, "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "account_password")
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

type peopleView struct {
	People    []*store.User
	LoadError bool
}

func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	view := peopleView{}
	people, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.log.Error("people list failed", "error", err)
		view.LoadError = true
	}
	view.People = people
	s.render(w, r, http.StatusOK, "app", "people", pageData{Title: "People", ActiveNav: "people", Data: view})
}

type personNewView struct {
	Username    string
	DisplayName string
	Role        string
}

func (s *Server) handlePersonNew(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "app", "person_new", pageData{
		Title: "New account", ActiveNav: "people", Data: personNewView{Role: string(store.RoleManager)},
	})
}

func (s *Server) handlePersonCreate(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	view := personNewView{
		Username:    r.PostForm.Get("username"),
		DisplayName: r.PostForm.Get("display_name"),
		Role:        r.PostForm.Get("role"),
	}
	refuse := func(status int, text string) {
		s.render(w, r, status, "app", "person_new", pageData{Title: "New account", ActiveNav: "people", Error: text, Data: view})
	}
	pw := r.PostForm.Get("password")
	if pw != r.PostForm.Get("password_confirm") {
		refuse(http.StatusUnprocessableEntity, "The two passwords do not match.")
		return
	}
	hash, err := s.cfg.HashParams.Hash(pw)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	}
	_, err = s.store.CreateUser(r.Context(), store.ActorOf(st.user), store.NewUser{
		Username: view.Username, DisplayName: view.DisplayName, Role: store.Role(view.Role), PasswordHash: hash,
	})
	switch {
	case isRefusal(err):
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("account create failed", "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "person_created")
	http.Redirect(w, r, "/people", http.StatusSeeOther)
}

// person loads the account named by the {id} path value, or answers the
// request (404, or 503 when the read failed) and returns nil.
func (s *Server) person(w http.ResponseWriter, r *http.Request) *store.User {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != r.PathValue("id") {
		s.renderError(w, r, http.StatusNotFound, "There is no such account.")
		return nil
	}
	u, err := s.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound, "There is no such account.")
		return nil
	}
	if err != nil {
		s.log.Error("account read failed", "error", err)
		s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its database right now. Try again in a moment.")
		return nil
	}
	return u
}

type personView struct {
	Person *store.User
	IsSelf bool
}

func (s *Server) renderPerson(w http.ResponseWriter, r *http.Request, status int, p *store.User, errText string) {
	s.render(w, r, status, "app", "person", pageData{
		Title: p.DisplayName, ActiveNav: "people", Error: errText,
		Data: personView{Person: p, IsSelf: p.ID == stateOf(r).user.ID},
	})
}

func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	if p := s.person(w, r); p != nil {
		s.renderPerson(w, r, http.StatusOK, p, "")
	}
}

func (s *Server) handlePersonPassword(w http.ResponseWriter, r *http.Request) {
	p := s.person(w, r)
	if p == nil {
		return
	}
	st := stateOf(r)
	if p.ID == st.user.ID {
		// Changing your own password asks for the current one.
		s.renderPerson(w, r, http.StatusUnprocessableEntity, p, "Change your own password on the Your account page.")
		return
	}
	pw := r.PostForm.Get("password")
	if pw != r.PostForm.Get("password_confirm") {
		s.renderPerson(w, r, http.StatusUnprocessableEntity, p, "The two passwords do not match.")
		return
	}
	hash, err := s.cfg.HashParams.Hash(pw)
	if err != nil {
		s.renderPerson(w, r, http.StatusUnprocessableEntity, p, sentence(err))
		return
	}
	if err := s.store.SetPassword(r.Context(), store.ActorOf(st.user), p.ID, hash, nil); err != nil {
		s.log.Error("password reset failed", "user_id", p.ID, "error", err)
		s.renderPerson(w, r, http.StatusInternalServerError, p, msgSaveFail)
		return
	}
	s.setFlash(w, "person_password")
	http.Redirect(w, r, "/people/"+strconv.FormatInt(p.ID, 10), http.StatusSeeOther)
}

func (s *Server) handlePersonDisable(w http.ResponseWriter, r *http.Request) {
	s.setPersonDisabled(w, r, true)
}

func (s *Server) handlePersonEnable(w http.ResponseWriter, r *http.Request) {
	s.setPersonDisabled(w, r, false)
}

func (s *Server) setPersonDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	p := s.person(w, r)
	if p == nil {
		return
	}
	err := s.store.SetDisabled(r.Context(), store.ActorOf(stateOf(r).user), p.ID, disabled)
	switch {
	case isRefusal(err):
		s.renderPerson(w, r, http.StatusUnprocessableEntity, p, sentence(err))
		return
	case err != nil:
		s.log.Error("account disable/enable failed", "user_id", p.ID, "error", err)
		s.renderPerson(w, r, http.StatusInternalServerError, p, msgSaveFail)
		return
	}
	if disabled {
		s.setFlash(w, "person_disabled")
	} else {
		s.setFlash(w, "person_enabled")
	}
	http.Redirect(w, r, "/people/"+strconv.FormatInt(p.ID, 10), http.StatusSeeOther)
}

const auditPageSize = 50

type auditView struct {
	Rows      []store.AuditEntry
	Paged     bool
	OlderID   int64 // 0 = no older page
	LoadError bool
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	view := auditView{}
	var before int64
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			s.renderError(w, r, http.StatusBadRequest, "That page link is not valid.")
			return
		}
		before = n
		view.Paged = true
	}
	rows, more, err := s.store.ListAudit(r.Context(), before, auditPageSize)
	if err != nil {
		s.log.Error("audit list failed", "error", err)
		view.LoadError = true
	}
	view.Rows = rows
	if more && len(rows) > 0 {
		view.OlderID = rows[len(rows)-1].ID
	}
	s.render(w, r, http.StatusOK, "app", "audit", pageData{Title: "Audit log", ActiveNav: "audit", Data: view})
}
