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
	"regexp"
	"sort"
	"strconv"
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

	"server_created":       {"success", "Server created. Press Start when you are ready."},
	"server_saved":         {"success", "Saved. A running server uses the changes after its next restart."},
	"server_starting":      {"success", "The server is starting."},
	"server_stopping":      {"success", "The server is stopping. It saves the world first."},
	"server_restarting":    {"success", "The server is restarting."},
	"server_deleted":       {"success", "Server deleted. Its world is kept until a parent removes it."},
	"server_restored":      {"success", "Server restored. It is stopped and may have a new port."},
	"server_purged":        {"success", "The world was deleted for good."},
	"join_published":       {"success", "The join page is published. Send its link to your friends."},
	"join_removed":         {"success", "The join page is gone. Its link no longer works."},
	"server_pack_saved":    {"success", "Texture pack saved. It is used from the next start of the server."},
	"settings_saved":       {"success", "Settings saved."},
	"review_saved":         {"success", "Chat review settings saved."},
	"review_started":       {"success", "A review was asked for. Load this page again in a minute. When there is no new chat, nothing is sent."},
	"review_notify_ok":     {"success", "A test notification was sent. Look at your phone."},
	"review_model_ok":      {"success", "The model answered in the right form."},
	"word_added":           {"success", "Watch word added."},
	"game_saved":           {"success", "Game settings saved. They are used from the next start of the server."},
	"addon_requested":      {"success", "Your request is with a parent now."},
	"addon_approved":       {"success", "The add-on is in the library."},
	"addon_declined":       {"success", "The request was declined."},
	"creator_made":         {"success", "The pack is ready to paint. Select a picture."},
	"texture_saved":        {"success", "Picture saved."},
	"texture_same":         {"success", "Nothing was changed, so nothing was saved."},
	"texture_reset":        {"success", "The game's own picture is back."},
	"creator_built":        {"success", "The pack is built and in the library. Choose it on a server page."},
	"creator_deleted":      {"success", "The pack is deleted from the creator."},
	"pack_imported":        {"success", "The pack is in the library."},
	"pack_waiting":         {"success", "The pack is sent. It waits for a parent to look at it."},
	"pack_approved":        {"success", "The pack is in the library."},
	"pack_declined":        {"success", "The pack was declined and its file is deleted."},
	"pack_retired":         {"success", "The pack is out of the library and its file is deleted."},
	"addon_retired":        {"success", "The add-on is out of the library. Servers drop it at their next start."},
	"server_addon_added":   {"success", "Add-on added. It is used from the next start of the server."},
	"server_addon_removed": {"success", "Add-on removed. It is gone from the next start of the server."},
	"word_removed":         {"success", "Watch word removed."},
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
		"asset":       func(name string) string { return ps.asset(name) },
		"datetime":    ps.datetime,
		"nsToMs":      func(ns int64) int64 { return ns / 1e6 },
		"initial":     initial,
		"pill":        pillClass,
		"gb":          gigabytes,
		"filesize":    fileSize,
		"basename":    path.Base,
		"mcversions":  mcVersions,
		"statusLabel": statusLabel,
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
	case "active", "parent", "running":
		return "pill pill-success"
	case "disabled", "problem":
		return "pill pill-danger"
	case "starting", "stopping", "downloading":
		return "pill pill-warning"
	case "manager":
		return "pill pill-info"
	}
	return "pill pill-neutral"
}

// statusLabel is the word shown in a server's status pill.
func statusLabel(code string) string {
	switch code {
	case "running":
		return "Running"
	case "starting":
		return "Starting"
	case "downloading":
		return "Downloading"
	case "stopping":
		return "Stopping"
	case "stopped":
		return "Stopped"
	case "problem":
		return "Problem"
	}
	return "Unknown"
}

// fileSize shows a byte count as "1.4 MB" or "310 KB".
func fileSize(n int64) string {
	if n >= 1<<20 {
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	}
	return strconv.FormatInt((n+1023)/1024, 10) + " KB"
}

var releaseRE = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){1,2}$`)

// mcVersions shows a list of Minecraft versions as "1.21.4", "1.21.3,
// 1.21.4" or "1.8.8 to 1.21.4". The catalogue sends them in no fixed
// order and mixed with snapshots, so the releases are sorted here. It is
// "" when the list names no release.
func mcVersions(list []string) string {
	var rel [][3]int
	for _, v := range list {
		if !releaseRE.MatchString(v) {
			continue
		}
		var n [3]int
		for i, part := range strings.Split(v, ".") {
			n[i], _ = strconv.Atoi(part)
		}
		rel = append(rel, n)
	}
	sort.Slice(rel, func(i, j int) bool {
		for k := range rel[i] {
			if rel[i][k] != rel[j][k] {
				return rel[i][k] < rel[j][k]
			}
		}
		return false
	})
	show := func(n [3]int) string {
		s := strconv.Itoa(n[0]) + "." + strconv.Itoa(n[1])
		if n[2] != 0 {
			s += "." + strconv.Itoa(n[2])
		}
		return s
	}
	switch {
	case len(rel) == 0:
		return ""
	case len(rel) > 3:
		return show(rel[0]) + " to " + show(rel[len(rel)-1])
	}
	out := make([]string, len(rel))
	for i, n := range rel {
		out[i] = show(n)
	}
	return strings.Join(out, ", ")
}

// gigabytes shows a memory size in MB as "2 GB" or "1.5 GB".
func gigabytes(mb int) string {
	if mb%1024 == 0 {
		return fmt.Sprintf("%d GB", mb/1024)
	}
	return fmt.Sprintf("%.1f GB", float64(mb)/1024)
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
