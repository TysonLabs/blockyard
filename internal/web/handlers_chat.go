package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TysonLabs/blockyard/internal/chatlog"
	"github.com/TysonLabs/blockyard/internal/store"
)

// ChatHealth tells whether a server's log is being read into the archive.
type ChatHealth interface {
	Connected(serverID int64) bool
}

const chatPageSize = 100

type chatView struct {
	Rows      []store.ChatEntry
	LoadError bool
	// The filter as the form shows it.
	ServerID  int64
	Player    string
	Kind      string
	Text      string
	WatchOnly bool
	Filtered  bool
	Paged     bool
	OlderURL  string
	FirstURL  string // the first page with the same filters
	// Choices for the filter.
	Servers []*store.Server
	Players []string
	Kinds   []chatlog.Kind
	// Words is the watch list; WeekHits counts events with one in 7 days.
	Words    []string
	WeekHits int
	// NotRead names the running servers whose log is not being read now.
	NotRead []string
	// Partial names the servers that do not log private messages.
	Partial []string
}

// renderChat shows the archive. Query values are filters only: a value
// that is not valid is answered with an error, never ignored, so that a
// parent does not read a wider list than they asked for.
func (s *Server) renderChat(w http.ResponseWriter, r *http.Request, status int, errText string) {
	ctx := r.Context()
	q := r.URL.Query()
	view := chatView{Kinds: chatlog.Kinds}
	f := store.ChatFilter{Limit: chatPageSize}
	bad := func() { s.renderError(w, r, http.StatusBadRequest, "That filter is not valid.") }
	// Refuse malformed and repeated filter values. Query.Get would silently
	// drop every value after the first, which can make the result wider than
	// the parent requested.
	for _, key := range []string{"server", "player", "kind", "q", "watch", "before"} {
		if values, present := q[key]; present && len(values) != 1 {
			bad()
			return
		}
	}
	if v := q.Get("server"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			bad()
			return
		}
		f.ServerID, view.ServerID = id, id
	}
	if v := strings.TrimSpace(q.Get("player")); v != "" {
		if len(v) > 64 {
			bad()
			return
		}
		f.Player, view.Player = v, v
	}
	if v := q.Get("kind"); v != "" {
		if !chatlog.Kind(v).Valid() {
			bad()
			return
		}
		f.Kind, view.Kind = chatlog.Kind(v), v
	}
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		if len(v) > 100 {
			bad()
			return
		}
		f.Text, view.Text = v, v
	}
	if values, present := q["watch"]; present {
		if values[0] != "1" {
			bad()
			return
		}
		f.WatchOnly, view.WatchOnly = true, true
	}
	view.Filtered = f.ServerID != 0 || f.Player != "" || f.Kind != "" || f.Text != "" || f.WatchOnly
	if values, present := q["before"]; present {
		v := values[0]
		at, id, ok := strings.Cut(v, ".")
		atNs, err1 := strconv.ParseInt(at, 10, 64)
		rowID, err2 := strconv.ParseInt(id, 10, 64)
		if !ok || err1 != nil || err2 != nil || atNs <= 0 || rowID <= 0 {
			bad()
			return
		}
		f.BeforeAtNs, f.BeforeID, view.Paged = atNs, rowID, true
	}

	rows, more, err := s.store.ListChat(ctx, f)
	if err != nil {
		s.log.Error("chat list failed", "error", err)
		view.LoadError = true
	}
	view.Rows = rows
	// Paging links keep the filters.
	next := url.Values{}
	for _, k := range []string{"server", "player", "kind", "q", "watch"} {
		if v := q.Get(k); v != "" {
			next.Set(k, v)
		}
	}
	view.FirstURL = "/chat"
	if len(next) > 0 {
		view.FirstURL += "?" + next.Encode()
	}
	if more && len(rows) > 0 {
		last := rows[len(rows)-1]
		next.Set("before", strconv.FormatInt(last.AtNs, 10)+"."+strconv.FormatInt(last.ID, 10))
		view.OlderURL = "/chat?" + next.Encode()
	}

	// The lists around the table. A failure of one of them is an error on
	// the page, not an empty list.
	fail := func(what string, err error) {
		s.log.Error("chat page read failed", "what", what, "error", err)
		view.LoadError = true
	}
	live, err := s.store.ListServers(ctx, false)
	if err != nil {
		fail("servers", err)
	}
	gone, err := s.store.ListServers(ctx, true)
	if err != nil {
		fail("deleted servers", err)
	}
	view.Servers = append(live, gone...)
	if view.Players, err = s.store.ChatPlayers(ctx); err != nil {
		fail("players", err)
	}
	if view.Words, err = s.store.WatchWords(ctx); err != nil {
		fail("watch words", err)
	}
	week := time.Now().Add(-7 * 24 * time.Hour).UnixNano()
	if view.WeekHits, err = s.store.CountWatchHits(ctx, week); err != nil {
		fail("watch hits", err)
	}
	for _, sv := range live {
		if sv.Desired == store.DesiredRunning && (s.chat == nil || !s.chat.Connected(sv.ID)) {
			view.NotRead = append(view.NotRead, sv.Name)
		}
		if !sv.Kind.FullChat() {
			view.Partial = append(view.Partial, sv.Name)
		}
	}
	s.render(w, r, status, "app", "chat", pageData{Title: "Chat", ActiveNav: "chat", Error: errText, Data: view})
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	s.renderChat(w, r, http.StatusOK, "")
}

func (s *Server) handleChatWordAdd(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	err := s.store.AddWatchWord(r.Context(), store.ActorOf(st.user), r.PostFormValue("word"))
	switch {
	case isRefusal(err):
		r.URL.RawQuery = ""
		s.renderChat(w, r, http.StatusUnprocessableEntity, sentence(err))
		return
	case err != nil:
		s.log.Error("watch word add failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "The word could not be saved. Try again.")
		return
	}
	s.setFlash(w, "word_added")
	http.Redirect(w, r, "/chat", http.StatusSeeOther)
}

func (s *Server) handleChatWordRemove(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	if err := s.store.RemoveWatchWord(r.Context(), store.ActorOf(st.user), r.PostFormValue("word")); err != nil {
		s.log.Error("watch word remove failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "The word could not be removed. Try again.")
		return
	}
	s.setFlash(w, "word_removed")
	http.Redirect(w, r, "/chat", http.StatusSeeOther)
}
