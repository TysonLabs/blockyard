// Package web is Blockyard's HTTP server: session-based pages rendered with
// html/template, styled with Tailwind and Alpine.js.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TysonLabs/blockyard/internal/auth"
	"github.com/TysonLabs/blockyard/internal/pack"
	"github.com/TysonLabs/blockyard/internal/servers"
	"github.com/TysonLabs/blockyard/internal/store"
)

// PlatformName is the product name in the page chrome.
const PlatformName = "Blockyard"

const (
	sessionCookie = "blockyard_session"
	flashCookie   = "blockyard_flash"
	// maxFormBytes caps a posted form. Every form here is a few short fields.
	maxFormBytes = 64 << 10
)

// Config is the server's settings.
type Config struct {
	// CookieSecure marks cookies Secure. Set it when the portal is served
	// over HTTPS; a plain-HTTP LAN install leaves it off.
	CookieSecure bool
	// Version is the build's version string.
	Version string
	// HashParams is the cost of new password hashes. The zero value means
	// auth.DefaultParams; tests set a cheap one.
	HashParams auth.Params
	// Catalogue is the public add-on catalogue. Nil turns the catalogue
	// pages off; the library that is already there keeps working.
	Catalogue Catalogue
	// AddonDir is where the library's files are kept.
	AddonDir string
	// Loaders says which Fabric loader version a modpack file names. Nil
	// means join pages offer no modpack file.
	Loaders Loaders
	// Games gets the game's own textures for the pack creator. Nil turns
	// the creator off.
	Games Games
	// Review is the chat review worker. Nil leaves the settings and the
	// history readable but offers no "run now" and no tests.
	Review Reviewer
	// PackDir is where the resource packs are kept. Empty turns imports
	// off.
	PackDir string
}

// Server holds the dependencies of the HTTP handlers.
type Server struct {
	cfg      Config
	store    *store.Store
	mgr      *servers.Manager
	chat     ChatHealth
	gate     catalogueGate
	log      *slog.Logger
	pages    *pageSet
	assets   *assetSet
	throttle *auth.Throttle
	now      func() time.Time
	// packFilesMu keeps a pack's database state and checksum-named file in
	// step across imports, declines and retires.
	packFilesMu sync.Mutex
	// files is the public file listener.
	files *FileServer
	// decoyHash is checked when a sign-in names no account.
	decoyHash string

	setupMu   sync.Mutex
	setupCode string // empty once an account exists
}

// New builds a server. When the database has no account yet it creates the
// one-time setup code; read it with SetupCode and show it on the host.
// chat may be nil: every running server then counts as not being read.
func New(ctx context.Context, cfg Config, st *store.Store, mgr *servers.Manager, chat ChatHealth, log *slog.Logger) (*Server, error) {
	pages, err := loadPages()
	if err != nil {
		return nil, err
	}
	assets, err := loadAssets()
	if err != nil {
		return nil, err
	}
	pages.asset = assets.url
	if cfg.HashParams == (auth.Params{}) {
		cfg.HashParams = auth.DefaultParams
	}
	decoy, err := cfg.HashParams.Decoy()
	if err != nil {
		return nil, err
	}
	s := &Server{
		decoyHash: decoy,
		cfg:       cfg,
		store:     st,
		mgr:       mgr,
		chat:      chat,
		log:       log,
		pages:     pages,
		assets:    assets,
		throttle:  auth.NewThrottle(time.Now),
		now:       time.Now,
	}
	n, err := st.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		b := make([]byte, 15)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		s.setupCode = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
	}
	if cfg.PackDir != "" {
		s.files = newFileServer(st, cfg.PackDir, log)
	}
	return s, nil
}

// StartFiles opens the public file listener on the port in the settings,
// if one is set. A port that cannot be opened is logged and shown on the
// settings page; the portal runs without it.
func (s *Server) StartFiles(ctx context.Context) error {
	if s.files == nil {
		return nil
	}
	set, err := s.store.Settings(ctx)
	if err != nil {
		return err
	}
	s.files.Apply(set.FilesPort)
	return nil
}

// StopFiles closes the public file listener.
func (s *Server) StopFiles() {
	if s.files != nil {
		s.files.Close()
	}
}

// Files is the public file listener, or nil when packs are off.
func (s *Server) Files() *FileServer { return s.files }

// SetupCode returns the one-time setup code, or "" when setup is complete.
// Whoever can read the host's console can create the first parent account.
func (s *Server) SetupCode() string {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	return s.setupCode
}

func (s *Server) checkSetupCode(typed string) bool {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupCode == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(typed), []byte(s.setupCode)) == 1
}

func (s *Server) clearSetupCode() {
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	s.setupCode = ""
}

// access is who may call a route.
type access int

const (
	// accessPublic needs no session: sign-in, setup, health, static files.
	accessPublic access = iota
	// accessUser needs any signed-in account.
	accessUser
	// accessParent needs a signed-in parent.
	accessParent
)

type route struct {
	pattern string // "METHOD /path", as http.ServeMux takes it
	access  access
	handler http.HandlerFunc
}

// uploads are the file upload routes and the bytes of multipart form each
// may send. Such a body is read only after the access check, so nobody
// without an account can make the host store a file.
// uploadTime is the longest an upload, or the download of a pack through
// the portal, may take.
const uploadTime = 20 * time.Minute

var uploads = map[string]int64{
	"POST /packs": pack.MaxBytes + 1<<20,
	// Pictures made in another program.
	"POST /creator/{id}/upload": maxPictureUpload + 1<<20,
	// The painter sends its picture in a form; a fine picture is larger
	// than an ordinary form may be.
	"POST /creator/{id}/paint": 1 << 20,
}

// routes is the whole route table. Every route states its access level, and
// TestRoutes_AccessMatrix walks this list, so a new route cannot skip it.
func (s *Server) routes() []route {
	return []route{
		{"GET /healthz", accessPublic, s.handleHealth},
		{"GET /static/", accessPublic, s.assets.serve},

		{"GET /setup", accessPublic, s.handleSetupForm},
		{"POST /setup", accessPublic, s.handleSetup},
		{"GET /login", accessPublic, s.handleLoginForm},
		{"POST /login", accessPublic, s.handleLogin},
		{"POST /logout", accessUser, s.handleLogout},

		{"GET /{$}", accessUser, s.handleHome},
		{"GET /account", accessUser, s.handleAccount},
		{"POST /account/password", accessUser, s.handleAccountPassword},

		{"GET /people", accessParent, s.handlePeople},
		{"GET /people/new", accessParent, s.handlePersonNew},
		{"POST /people", accessParent, s.handlePersonCreate},
		{"GET /people/{id}", accessParent, s.handlePerson},
		{"POST /people/{id}/password", accessParent, s.handlePersonPassword},
		{"POST /people/{id}/disable", accessParent, s.handlePersonDisable},
		{"POST /people/{id}/enable", accessParent, s.handlePersonEnable},

		{"GET /audit", accessParent, s.handleAudit},

		// Servers: any signed-in account works inside the parent's limits.
		{"GET /servers/new", accessUser, s.handleServerNew},
		{"POST /servers", accessUser, s.handleServerCreate},
		{"GET /servers/{id}", accessUser, s.handleServer},
		{"GET /servers/{id}/edit", accessUser, s.handleServerEdit},
		{"POST /servers/{id}", accessUser, s.handleServerUpdate},
		{"POST /servers/{id}/start", accessUser, s.handleServerStart},
		{"POST /servers/{id}/stop", accessUser, s.handleServerStop},
		{"POST /servers/{id}/restart", accessUser, s.handleServerRestart},
		{"POST /servers/{id}/delete", accessUser, s.handleServerDelete},

		// The limits, and what happens to a deleted server's world.
		{"GET /addons", accessUser, s.handleAddons},
		{"GET /addons/find", accessUser, s.handleAddonFind},
		{"GET /addons/find/{project}", accessUser, s.handleAddonProject},
		{"POST /addons/requests", accessUser, s.handleAddonRequest},
		{"GET /servers/{id}/game", accessUser, s.handleGameSettings},
		{"POST /servers/{id}/game", accessUser, s.handleGameSettingsSave},
		{"POST /servers/{id}/pack", accessUser, s.handleServerPack},
		{"POST /servers/{id}/addons", accessUser, s.handleServerAddonAdd},
		{"POST /servers/{id}/addons/{addon}/remove", accessUser, s.handleServerAddonRemove},
		{"POST /library/requests/{id}/approve", accessParent, s.handleAddonApprove},
		{"POST /library/requests/{id}/decline", accessParent, s.handleAddonDecline},
		{"POST /library/{id}/retire", accessParent, s.handleAddonRetire},

		// Resource packs. Anybody signed in imports and looks; an import by
		// a server manager waits for a parent.
		{"GET /packs", accessUser, s.handlePacks},
		{"POST /packs", accessUser, s.handlePackImport},
		{"GET /packs/{id}", accessUser, s.handlePack},
		{"GET /packs/{id}/file", accessUser, s.handlePackFile},
		{"GET /packs/{id}/download", accessUser, s.handlePackDownload},
		{"POST /library/packs/{id}/approve", accessParent, s.handlePackApprove},
		{"POST /library/packs/{id}/decline", accessParent, s.handlePackDecline},
		{"POST /library/packs/{id}/retire", accessParent, s.handlePackRetire},

		// A server's join page for friends, on the public listener.
		{"POST /servers/{id}/join", accessUser, s.handleServerJoin},
		{"POST /servers/{id}/join/off", accessUser, s.handleServerJoinOff},

		// The pack creator: paint the game's pictures, build a pack.
		{"GET /creator", accessUser, s.handleCreator},
		{"POST /creator", accessUser, s.handleCreatorNew},
		{"GET /creator/guide", accessUser, s.handleCreatorGuide},
		{"GET /creator/{id}", accessUser, s.handleProject},
		{"GET /creator/{id}/export", accessUser, s.handleProjectExport},
		{"POST /creator/{id}/upload", accessUser, s.handleProjectUpload},
		{"GET /creator/{id}/texture", accessUser, s.handleProjectTexture},
		{"GET /creator/{id}/paint", accessUser, s.handlePaint},
		{"POST /creator/{id}/paint", accessUser, s.handlePaintSave},
		{"POST /creator/{id}/build", accessUser, s.handleProjectBuild},
		{"POST /creator/{id}/delete", accessUser, s.handleProjectDelete},
		{"GET /chat", accessParent, s.handleChat},
		{"POST /chat/words", accessParent, s.handleChatWordAdd},
		{"POST /chat/words/remove", accessParent, s.handleChatWordRemove},
		{"GET /chat/review", accessParent, s.handleReview},
		{"POST /chat/review", accessParent, s.handleReviewSave},
		{"POST /chat/review/run", accessParent, s.handleReviewRun},
		{"POST /chat/review/test", accessParent, s.handleReviewTest},
		{"GET /settings", accessParent, s.handleSettings},
		{"POST /settings", accessParent, s.handleSettingsSave},
		{"GET /trash", accessParent, s.handleTrash},
		{"POST /trash/{id}/restore", accessParent, s.handleTrashRestore},
		{"POST /trash/{id}/purge", accessParent, s.handleTrashPurge},
	}
}

// Handler returns the server's root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes() {
		mux.Handle(rt.pattern, s.guard(rt))
	}
	// Browsers mark cross-site requests (Sec-Fetch-Site, Origin). Refusing
	// unsafe cross-origin requests covers the forms that have no session
	// yet (sign-in, setup); signed-in forms also carry a CSRF token.
	cop := http.NewCrossOriginProtection()
	return s.recoverPanics(securityHeaders(cop.Handler(mux)))
}

type ctxKey struct{}

// reqState is what guard resolved for one request.
type reqState struct {
	sess *store.Session
	user *store.User
}

func stateOf(r *http.Request) *reqState {
	if st, ok := r.Context().Value(ctxKey{}).(*reqState); ok {
		return st
	}
	return &reqState{}
}

func unsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

// guard resolves the session, then enforces the route's access level and,
// for an unsafe method on a signed-in route, the CSRF token. Handlers never
// repeat these checks.
func (s *Server) guard(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &reqState{}
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			sess, user, err := s.store.SessionUser(r.Context(), c.Value)
			switch {
			case err == nil:
				st.sess, st.user = sess, user
			case errors.Is(err, store.ErrNotFound):
				s.clearCookie(w, sessionCookie)
			default:
				// The session could not be read. That is not "signed out":
				// refuse the request instead of guessing.
				s.log.Error("session read failed", "error", err)
				s.renderError(w, r, http.StatusServiceUnavailable, "Blockyard cannot read its database right now. Try again in a moment.")
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, st))

		if unsafeMethod(r.Method) && uploads[rt.pattern] == 0 {
			r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
			if err := r.ParseForm(); err != nil {
				s.renderError(w, r, http.StatusBadRequest, "That form could not be read.")
				return
			}
		}

		if rt.access != accessPublic {
			if st.user == nil {
				if unsafeMethod(r.Method) {
					s.renderError(w, r, http.StatusUnauthorized, "Your session has ended. Sign in again.")
					return
				}
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			if rt.access == accessParent && st.user.Role != store.RoleParent {
				s.renderError(w, r, http.StatusForbidden, "Only a parent account can open this page.")
				return
			}
			if unsafeMethod(r.Method) && uploads[rt.pattern] > 0 {
				// A large file needs longer than the portal's usual
				// timeouts. The connection may not support a deadline of
				// its own; then the usual ones stay.
				rc := http.NewResponseController(w)
				rc.SetReadDeadline(time.Now().Add(uploadTime))
				rc.SetWriteDeadline(time.Now().Add(uploadTime))
				// Only a multipart form may be that large.
				limit := int64(maxFormBytes)
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
					limit = uploads[rt.pattern]
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
				err := r.ParseMultipartForm(1 << 20)
				if errors.Is(err, http.ErrNotMultipart) {
					err = nil // ParseMultipartForm read the plain form first
				}
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
				var tooLarge *http.MaxBytesError
				switch {
				case errors.As(err, &tooLarge):
					s.renderError(w, r, http.StatusRequestEntityTooLarge, "That file is too large.")
					return
				case err != nil:
					s.renderError(w, r, http.StatusBadRequest, "That form could not be read.")
					return
				}
			}
			if unsafeMethod(r.Method) {
				typed := r.PostForm.Get("csrf_token")
				if typed == "" || subtle.ConstantTimeCompare([]byte(typed), []byte(st.sess.CSRFToken)) != 1 {
					s.renderError(w, r, http.StatusForbidden, "This form has expired. Go back, reload the page and try again.")
					return
				}
			}
		}
		rt.handler(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	// Alpine.js evaluates its attribute expressions with new Function, which
	// needs 'unsafe-eval'. Inline scripts and styles stay blocked, and no
	// template puts page data inside an Alpine expression.
	const csp = "default-src 'self'; script-src 'self' 'unsafe-eval'; style-src 'self'; img-src 'self' data:; " +
		"font-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Pages are per-person; static files set their own policy.
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("handler panic", "panic", v, "method", r.Method, "path", r.URL.Path)
				http.Error(w, "Internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// clientAddr is the peer's address without the port. Blockyard is served
// directly on the LAN, so forwarding headers are never trusted.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err := s.store.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("database unavailable\n"))
		return
	}
	w.Write([]byte("ok\n"))
}
