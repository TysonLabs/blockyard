package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/TysonLabs/blockyard/internal/chatlog"
)

// ChatRow is one event to archive.
type ChatRow struct {
	AtNs int64 // unix nanoseconds
	chatlog.Event
}

// ChatEntry is one archived event, as a page shows it.
type ChatEntry struct {
	ID         int64
	ServerID   int64
	ServerName string
	AtNs       int64
	Kind       chatlog.Kind
	Player     string
	Target     string
	Body       string
	// Hit is the watch word found in the text, or "".
	Hit string
}

// At is the event's time in unix milliseconds.
func (e ChatEntry) At() int64 { return e.AtNs / 1e6 }

// AppendChat archives events of one server and records how far its log has
// been read, in one transaction. An event that is already there is skipped,
// so reading a stretch of log twice is harmless. The cursor only moves
// forward. added is how many events were new.
func (s *Store) AppendChat(ctx context.Context, serverID int64, rows []ChatRow, cursorNs int64) (added int, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		added = 0
		for _, r := range rows {
			if !r.Kind.Valid() {
				return errors.New("chat event has an unknown kind")
			}
			res, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO chat_events (server_id, at_ns, kind, player, target, body) VALUES (?, ?, ?, ?, ?, ?)`,
				serverID, r.AtNs, string(r.Kind), r.Player, r.Target, r.Body)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			added += int(n)
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO chat_cursors (server_id, at_ns, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT (server_id) DO UPDATE SET at_ns = max(at_ns, excluded.at_ns), updated_at = excluded.updated_at`,
			serverID, cursorNs, s.nowMillis())
		return err
	})
	return added, err
}

// ChatCursor is how far a server's log has been read, in unix nanoseconds.
// It is 0 for a server that was never read.
func (s *Store) ChatCursor(ctx context.Context, serverID int64) (int64, error) {
	var ns int64
	err := s.db.QueryRowContext(ctx, "SELECT at_ns FROM chat_cursors WHERE server_id = ?", serverID).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ns, err
}

// ChatFilter narrows ListChat. Zero values mean "any".
type ChatFilter struct {
	ServerID  int64
	Player    string       // exact name, as sender or receiver; case is ignored
	Kind      chatlog.Kind // one kind
	Text      string       // part of the text; case is ignored for a-z
	WatchOnly bool         // only events that contain a watch word
	// BeforeAtNs and BeforeID continue a listing after its last entry.
	BeforeAtNs int64
	BeforeID   int64
	Limit      int
}

// ChatPageMax is the largest page ListChat returns.
const ChatPageMax = 200

const watchHitSQL = `EXISTS (SELECT 1 FROM watch_words w WHERE instr(lower(e.body), lower(w.word)) > 0)`

// ListChat returns archived events, newest first. more reports whether
// older ones exist.
func (s *Store) ListChat(ctx context.Context, f ChatFilter) (rows []ChatEntry, more bool, err error) {
	limit := f.Limit
	if limit <= 0 || limit > ChatPageMax {
		limit = ChatPageMax
	}
	words, err := s.WatchWords(ctx)
	if err != nil {
		return nil, false, err
	}
	q := `SELECT e.id, e.server_id, sv.name, e.at_ns, e.kind, e.player, e.target, e.body
	      FROM chat_events e JOIN servers sv ON sv.id = e.server_id WHERE 1 = 1`
	var args []any
	if f.ServerID > 0 {
		q += " AND e.server_id = ?"
		args = append(args, f.ServerID)
	}
	if f.Player != "" {
		q += " AND (e.player = ? COLLATE NOCASE OR e.target = ? COLLATE NOCASE)"
		args = append(args, f.Player, f.Player)
	}
	if f.Kind != "" {
		q += " AND e.kind = ?"
		args = append(args, string(f.Kind))
	}
	if f.Text != "" {
		q += " AND instr(lower(e.body), lower(?)) > 0"
		args = append(args, f.Text)
	}
	if f.WatchOnly {
		q += " AND " + watchHitSQL
	}
	if f.BeforeAtNs > 0 {
		q += " AND (e.at_ns < ? OR (e.at_ns = ? AND e.id < ?))"
		args = append(args, f.BeforeAtNs, f.BeforeAtNs, f.BeforeID)
	}
	q += " ORDER BY e.at_ns DESC, e.id DESC LIMIT ?"
	args = append(args, limit+1)
	res, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer res.Close()
	for res.Next() {
		var e ChatEntry
		var kind string
		if err := res.Scan(&e.ID, &e.ServerID, &e.ServerName, &e.AtNs, &kind, &e.Player, &e.Target, &e.Body); err != nil {
			return nil, false, err
		}
		e.Kind = chatlog.Kind(kind)
		e.Hit = watchHit(e.Body, words)
		rows = append(rows, e)
	}
	if err := res.Err(); err != nil {
		return nil, false, err
	}
	if len(rows) > limit {
		return rows[:limit], true, nil
	}
	return rows, false, nil
}

// watchHit returns the first watch word found in text. It matches the way
// the SQL filter does: a-z without regard to case.
func watchHit(text string, words []string) string {
	low := asciiLower(text)
	for _, w := range words {
		if strings.Contains(low, asciiLower(w)) {
			return w
		}
	}
	return ""
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

// CountWatchHits counts archived events since sinceNs that contain a watch word.
func (s *Store) CountWatchHits(ctx context.Context, sinceNs int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM chat_events e WHERE e.at_ns >= ? AND "+watchHitSQL, sinceNs).Scan(&n)
	return n, err
}

// ChatPlayers lists the names seen in the archive, for a filter.
func (s *Store) ChatPlayers(ctx context.Context) ([]string, error) {
	res, err := s.db.QueryContext(ctx, "SELECT DISTINCT player FROM chat_events WHERE player <> '' ORDER BY player COLLATE NOCASE LIMIT 500")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []string
	for res.Next() {
		var p string
		if err := res.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, res.Err()
}

// Watch word errors. Their text is shown to the person.
var (
	ErrBadWatchWord      = errors.New("a watch word is 2 to 40 characters: letters, digits, spaces, - and '")
	ErrTooManyWatchWords = errors.New("the list holds at most 200 watch words")
)

var watchWordRE = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} '-]{0,38}[\p{L}\p{N}]$`)

const maxWatchWords = 200

// WatchWords lists the watch words in alphabetical order.
func (s *Store) WatchWords(ctx context.Context) ([]string, error) {
	res, err := s.db.QueryContext(ctx, "SELECT word FROM watch_words ORDER BY word COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []string
	for res.Next() {
		var w string
		if err := res.Scan(&w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, res.Err()
}

// AddWatchWord adds a word a parent wants pointed out in the archive.
// Adding a word that is there already changes nothing.
func (s *Store) AddWatchWord(ctx context.Context, actor Actor, word string) error {
	word = strings.Join(strings.Fields(word), " ")
	if !watchWordRE.MatchString(word) {
		return ErrBadWatchWord
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		// A duplicate is a no-op even when the list is already full.
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM watch_words WHERE word = ?", word).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			return nil
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM watch_words").Scan(&n); err != nil {
			return err
		}
		if n >= maxWatchWords {
			return ErrTooManyWatchWords
		}
		now := s.nowMillis()
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO watch_words (word, created_at) VALUES (?, ?)", word, now)
		if err != nil {
			return err
		}
		if added, err := res.RowsAffected(); err != nil || added == 0 {
			return err
		}
		return audit(ctx, tx, now, actor, "chat.word_add", word, "")
	})
}

// RemoveWatchWord removes a watch word. A word that is not there is not an error.
func (s *Store) RemoveWatchWord(ctx context.Context, actor Actor, word string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var stored string
		err := tx.QueryRowContext(ctx, "SELECT word FROM watch_words WHERE word = ?", word).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM watch_words WHERE word = ?", stored); err != nil {
			return err
		}
		return audit(ctx, tx, s.nowMillis(), actor, "chat.word_remove", stored, "")
	})
}
