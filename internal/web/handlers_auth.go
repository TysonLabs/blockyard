package web

import (
	"errors"
	"net/http"

	"github.com/TysonLabs/blockyard/internal/auth"
	"github.com/TysonLabs/blockyard/internal/store"
)

// One sentence for every failed sign-in, so the answer never says whether
// the account exists, is disabled, or the password was wrong.
const (
	msgBadLogin  = "That username and password do not match an active account."
	msgThrottled = "Too many failed attempts. Wait 15 minutes, then try again."
	msgSaveFail  = "Blockyard could not save that. Try again in a moment."
)

// unknownAccount is the throttle key for a typed username that fails the
// grammar. Typed text never becomes a key, so the throttle table cannot be
// filled with it.
const unknownAccount = "?"

// setupAccount is the throttle key for setup-code guesses. Like unknownAccount
// it is not a valid username, so it cannot collide with an account.
const setupAccount = "?setup"

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user *store.User) error {
	token, _, err := s.store.CreateSession(r.Context(), user.ID, user.PasswordHash)
	if err != nil {
		return err
	}
	s.setCookie(w, sessionCookie, token, store.SessionLifetime)
	return nil
}

type setupView struct {
	Username    string
	DisplayName string
}

func (s *Server) handleSetupForm(w http.ResponseWriter, r *http.Request) {
	if s.SetupCode() == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "auth", "setup", pageData{Title: "Set up Blockyard", Data: setupView{}})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.SetupCode() == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	view := setupView{Username: r.PostForm.Get("username"), DisplayName: r.PostForm.Get("display_name")}
	refuse := func(status int, text string) {
		s.render(w, r, status, "auth", "setup", pageData{Title: "Set up Blockyard", Error: text, Data: view})
	}
	addr := clientAddr(r)
	if !s.throttle.Allow(setupAccount, addr) {
		refuse(http.StatusTooManyRequests, msgThrottled)
		return
	}
	if !s.checkSetupCode(r.PostForm.Get("setup_code")) {
		s.throttle.Fail(setupAccount, addr)
		refuse(http.StatusUnprocessableEntity, "That setup code is not correct. Copy it from the Blockyard log on the host.")
		return
	}
	s.throttle.Succeed(setupAccount, addr)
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
	u, err := s.store.CreateFirstParent(r.Context(), store.NewUser{
		Username: view.Username, DisplayName: view.DisplayName, PasswordHash: hash,
	})
	switch {
	case errors.Is(err, store.ErrSetupDone):
		s.clearSetupCode()
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	case isRefusal(err):
		refuse(http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("setup failed", "error", err)
		refuse(http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.clearSetupCode()
	s.log.Info("setup complete", "user_id", u.ID)
	if err := s.startSession(w, r, u); err != nil {
		s.log.Error("session create failed", "error", err)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type loginView struct {
	Username string
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if stateOf(r).user != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if s.SetupCode() != "" {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "auth", "login", pageData{Title: "Sign in", Data: loginView{}})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	typed := r.PostForm.Get("username")
	pw := r.PostForm.Get("password")
	refuse := func(status int, text string) {
		s.render(w, r, status, "auth", "login", pageData{Title: "Sign in", Error: text, Data: loginView{Username: typed}})
	}
	account, err := store.NormalizeUsername(typed)
	if err != nil {
		account = unknownAccount
	}
	addr := clientAddr(r)
	if !s.throttle.Allow(account, addr) {
		refuse(http.StatusTooManyRequests, msgThrottled)
		return
	}

	var user *store.User
	if account != unknownAccount {
		user, err = s.store.UserByUsername(r.Context(), account)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			// The account could not be read. Do not count it as a wrong
			// password, and do not let anyone in.
			s.throttle.Cancel(account, addr)
			s.log.Error("sign-in lookup failed", "error", err)
			refuse(http.StatusServiceUnavailable, "Blockyard cannot read its database right now. Try again in a moment.")
			return
		}
	}
	ok := false
	if user != nil {
		ok, err = auth.VerifyPassword(user.PasswordHash, pw)
		if err != nil {
			s.log.Error("stored password hash is unreadable", "user_id", user.ID)
			ok = false
		}
	} else {
		auth.VerifyPassword(s.decoyHash, pw)
	}
	if !ok || user.Disabled {
		locked := s.throttle.Fail(account, addr)
		// The audit row names the account only when it exists: text typed
		// into the username box (sometimes a password) is never stored.
		target := "(unknown account)"
		if user != nil {
			target = user.Username
		}
		action := "session.login_failed"
		if locked {
			action = "session.login_locked"
		}
		if err := s.store.Audit(r.Context(), store.Actor{Name: "anonymous"}, action, target, "addr="+addr); err != nil {
			s.log.Error("audit write failed", "action", action, "error", err)
		}
		refuse(http.StatusUnprocessableEntity, msgBadLogin)
		return
	}
	if err := s.startSession(w, r, user); err != nil {
		s.throttle.Cancel(account, addr)
		if errors.Is(err, store.ErrNotFound) {
			// Disabled between the check and the session insert.
			refuse(http.StatusUnprocessableEntity, msgBadLogin)
			return
		}
		s.log.Error("session create failed", "error", err)
		refuse(http.StatusInternalServerError, "Blockyard could not sign you in. Try again in a moment.")
		return
	}
	s.throttle.Succeed(account, addr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	if err := s.store.DeleteSession(r.Context(), store.ActorOf(st.user), st.sess.TokenHash); err != nil {
		s.log.Error("sign-out failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "Blockyard could not sign you out. Try again in a moment.")
		return
	}
	s.clearCookie(w, sessionCookie)
	s.setFlash(w, "signed_out")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// refusals are the errors whose text is a fixed sentence written for the
// person. Anything else is logged and shown as a generic failure.
var refusals = []error{
	auth.ErrWeakPassword,
	store.ErrUsernameTaken, store.ErrBadUsername, store.ErrBadDisplayName, store.ErrBadRole,
	store.ErrLastParent, store.ErrSelf,

	store.ErrBadServerName, store.ErrServerNameTaken, store.ErrBadKind, store.ErrKindNotAllowed, store.ErrBadVersion,
	store.ErrBadMemory, store.ErrBadMOTD, store.ErrBadGameRule, store.ErrBadPlayerName, store.ErrTooManyPlayers, store.ErrOperatorNotAllowed, store.ErrBadWatchWord, store.ErrTooManyWatchWords,
	store.ErrPropLocked, store.ErrPropManaged, store.ErrPropGated, store.ErrPropValue, store.ErrPropRange, store.ErrPropHasField,
	store.ErrPropLine, store.ErrPropTwice, store.ErrTooManyProps, store.ErrPropLineValue,
	store.ErrBadPackName, store.ErrBadPackFile, store.ErrPackExists, store.ErrTooManyPending, store.ErrPackLibraryFull, store.ErrPackNotPending,
	store.ErrPackNotInLibrary, store.ErrBadFilesPort,
	store.ErrJoinPagesOff, store.ErrBadJoin,
	store.ErrBadReviewURL, store.ErrBadReviewModel, store.ErrBadReviewInterval, store.ErrBadNtfyURL, store.ErrBadNtfyTopic, store.ErrBadMinSeverity,
	store.ErrBadProjectName, store.ErrTooManyProjects, store.ErrTooManyTextures, store.ErrBadTexture, store.ErrNothingPainted,
	store.ErrBadAddon, store.ErrBadReason, store.ErrAlreadyInLibrary, store.ErrAlreadyAsked, store.ErrTooManyRequests,
	store.ErrLibraryFull, store.ErrNotPending, store.ErrAddonRetired, store.ErrWrongLoader, store.ErrTooManyAddons,
	store.ErrEULA, store.ErrServerLimit, store.ErrRunningLimit, store.ErrNoFreePort, store.ErrServerDeleted,
	store.ErrNotDeleted, store.ErrPurged, store.ErrNotRunning,
	store.ErrBadImage, store.ErrBadPublicHost, store.ErrBadLimit, store.ErrBadPortRange,
}

func isRefusal(err error) bool {
	for _, r := range refusals {
		if errors.Is(err, r) {
			return true
		}
	}
	return false
}

// sentence turns a refusal into the sentence shown on the page.
func sentence(err error) string {
	for _, r := range refusals {
		if errors.Is(err, r) {
			msg := r.Error()
			return string(msg[0]-'a'+'A') + msg[1:] + "."
		}
	}
	return msgSaveFail
}
