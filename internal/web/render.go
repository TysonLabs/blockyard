package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/TysonLabs/blockyard/internal/store"
	webassets "github.com/TysonLabs/blockyard/web"
)

// pageData is what every template receives.
type pageData struct {
	PlatformName string
	Title        string
	ActiveNav    string
	User         *store.User // nil on the sign-in and setup pages
	CSRFToken    string
	Flash        *flash
	Version      string
	// Error is a refusal to show above the form that was posted.
	Error string
	Data  any
}

// flash is a one-time message shown after a redirect. The cookie carries
// only a code from this closed list, never text.
type flash struct {
	Kind string // success | error
	Text string
}

var flashes = map[string]flash{
	"person_created":   {"success", "Account created."},
	"person_disabled":  {"success", "Account disabled. Its sessions are ended."},
	"person_enabled":   {"success", "Account enabled."},
	"person_password":  {"success", "Password changed. That account's sessions are ended."},
	"account_password": {"success", "Password changed. Your other sessions are ended."},
	"signed_out":       {"success", "You are signed out."},
}

func (s *Server) setFlash(w http.ResponseWriter, code string) {
	if _, ok := flashes[code]; !ok {
		panic("unknown flash code " + code)
	}
	s.setCookie(w, flashCookie, code, time.Minute)
}

func (s *Server) takeFlash(w http.ResponseWriter, r *http.Request) *flash {
	c, err := r.Cookie(flashCookie)
	if err != nil {
		return nil
	}
	s.clearCookie(w, flashCookie)
	if f, ok := flashes[c.Value]; ok {
		return &f
	}
	return nil
}

// pageSet holds one parsed template tree per page: the layouts, the
// partials and that page's own "content".
type pageSet struct {
	pages map[string]*template.Template
	asset func(string) string
	loc   *time.Location
}

func loadPages() (*pageSet, error) {
	ps := &pageSet{pages: map[string]*template.Template{}, loc: time.Local}
	funcs := template.FuncMap{
		"asset":    func(name string) string { return ps.asset(name) },
		"datetime": ps.datetime,
		"initial":  initial,
		"pill":     pillClass,
	}
	shared := []string{"templates/layouts/*.html", "templates/partials/*.html", "templates/partials/icons/*.html"}
	names, err := fs.Glob(webassets.FS, "templates/pages/*.html")
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no page templates embedded")
	}
	for _, n := range names {
		t, err := template.New("").Funcs(funcs).ParseFS(webassets.FS, append(shared[:len(shared):len(shared)], n)...)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", n, err)
		}
		ps.pages[strings.TrimSuffix(path.Base(n), ".html")] = t
	}
	return ps, nil
}

// datetime formats a unix-millisecond time in the server's time zone.
func (ps *pageSet) datetime(ms int64) string {
	return time.UnixMilli(ms).In(ps.loc).Format("Jan 2, 2006 3:04 PM")
}

// initial is the first letter of a name, uppercased, for the shell avatar.
func initial(name string) string {
	for _, r := range strings.TrimSpace(name) {
		return strings.ToUpper(string(r))
	}
	return "?"
}

// pillClass maps a status word to its pill class. Pages never pick a pill
// colour themselves.
func pillClass(status string) string {
	switch status {
	case "active", "parent":
		return "pill pill-success"
	case "disabled":
		return "pill pill-danger"
	case "manager":
		return "pill pill-info"
	}
	return "pill pill-neutral"
}

// render writes a page inside a layout ("app" or "auth"). The page is built
// in a buffer first, so a template error never sends half a page.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, layout, page string, pd pageData) {
	t := s.pages.pages[page]
	if t == nil {
		panic("unknown page " + page)
	}
	st := stateOf(r)
	pd.PlatformName = PlatformName
	pd.Version = s.cfg.Version
	pd.User = st.user
	if st.sess != nil {
		pd.CSRFToken = st.sess.CSRFToken
	}
	if pd.Flash == nil && status == http.StatusOK {
		pd.Flash = s.takeFlash(w, r)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, layout, pd); err != nil {
		s.log.Error("render failed", "page", page, "error", err)
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

// renderError shows a refusal as a full page. text is a fixed sentence,
// never an error's own text.
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int, text string) {
	layout := "auth"
	if stateOf(r).user != nil {
		layout = "app"
	}
	s.render(w, r, status, layout, "error", pageData{Title: http.StatusText(status), Error: text})
}

// assetSet serves the embedded static files. Each URL carries a hash of the
// file's content, so a browser can cache it forever and still get a new
// build's files at once.
type assetSet struct {
	fsys   fs.FS
	hashes map[string]string
	files  http.Handler
}

func loadAssets() (*assetSet, error) {
	sub, err := fs.Sub(webassets.FS, "static")
	if err != nil {
		return nil, err
	}
	a := &assetSet{fsys: sub, hashes: map[string]string{}, files: http.FileServerFS(sub)}
	err = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		a.hashes[p] = hex.EncodeToString(sum[:6])
		return nil
	})
	if err != nil {
		return nil, err
	}
	return a, nil
}

// url is the template func "asset": the versioned URL of a static file.
func (a *assetSet) url(name string) string {
	h, ok := a.hashes[name]
	if !ok {
		panic("unknown static file " + name)
	}
	return "/static/" + name + "?v=" + h
}

func (a *assetSet) serve(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	h, ok := a.hashes[name]
	if !ok {
		// Also refuses directory listings: only known files are served.
		http.NotFound(w, r)
		return
	}
	// The embedded files carry no modification time. The content hash is the
	// validator, so an unversioned URL (a font named in the CSS) revalidates
	// with a 304 instead of a new download.
	w.Header().Set("ETag", `"`+h+`"`)
	if r.URL.Query().Get("v") == h {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.StripPrefix("/static/", a.files).ServeHTTP(w, r)
}
