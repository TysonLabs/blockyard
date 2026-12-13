package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

// Join pages. A server manager can publish a page for one server that
// friends open from the internet: the address, the Minecraft version and
// the mods a player's game needs, with a modpack file. A parent's switch
// allows it. The page has a random name and is static: what the public
// listener hands out was made in the portal, by a signed-in person.

// Refusals of join pages.
var (
	ErrJoinPagesOff = errors.New("a parent has not allowed join pages (Settings)")
	ErrBadJoin      = errors.New("the join page could not be made")
)

// JoinMod is one mod on a join page.
type JoinMod struct {
	Title    string `json:"title"`
	Version  string `json:"version"`
	Slug     string `json:"slug"`
	Optional bool   `json:"optional,omitempty"`
}

// JoinDoc is what a join page says about mods, as it was when published.
type JoinDoc struct {
	// Mods are the mods a player's game needs or can use.
	Mods []JoinMod `json:"mods"`
	// ServerOnly counts mods that only the server needs.
	ServerOnly int `json:"server_only,omitempty"`
	// Loader is the Fabric loader version of the modpack file, or "".
	Loader string `json:"loader,omitempty"`
}

// Join is a server's published join page.
type Join struct {
	ServerID      int64
	PublicID      string
	Doc           JoinDoc
	HasModpack    bool
	Mark          string
	PublishedName string
	PublishedAt   int64
}

// JoinMark names the server state a join page is made from: the kind, the
// Minecraft version and the add-ons. A page whose mark is not the
// server's present one is out of date.
func JoinMark(sv *Server, addons []*Addon) string {
	ids := make([]string, 0, len(addons))
	for _, a := range addons {
		ids = append(ids, itoa(a.ID))
	}
	sort.Strings(ids)
	return string(sv.Kind) + "|" + sv.Version + "|" + strings.Join(ids, ",")
}

const joinCols = "server_id, public_id, doc, mrpack IS NOT NULL, mark, published_name, published_at"

func scanJoin(row interface{ Scan(...any) error }) (*Join, error) {
	var j Join
	var doc string
	err := row.Scan(&j.ServerID, &j.PublicID, &doc, &j.HasModpack, &j.Mark, &j.PublishedName, &j.PublishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(doc), &j.Doc); err != nil {
		return nil, err
	}
	return &j, nil
}

// PublishJoin makes or renews a server's join page. The page keeps its
// random name when it is renewed, so a link that friends have stays good.
// mrpack is the modpack file, or nil when the server needs none.
func (s *Store) PublishJoin(ctx context.Context, actor Actor, serverID int64, doc JoinDoc, mrpack []byte, mark string) (*Join, error) {
	raw, err := json.Marshal(doc)
	if err != nil || len(raw) > 262144 || len(mrpack) > 1<<20 || mark == "" {
		return nil, ErrBadJoin
	}
	newID, err := randomPublicID()
	if err != nil {
		return nil, err
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		sv, err := liveServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		if !set.AllowJoinPages {
			return ErrJoinPagesOff
		}
		now := s.nowMillis()
		var pack any
		if len(mrpack) > 0 {
			pack = mrpack
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO server_joins (server_id, public_id, doc, mrpack, mark, published_name, published_at) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (server_id) DO UPDATE SET doc = excluded.doc, mrpack = excluded.mrpack, mark = excluded.mark,
			  published_name = excluded.published_name, published_at = excluded.published_at`,
			serverID, newID, string(raw), pack, mark, actor.Name, now); err != nil {
			return err
		}
		detail := itoa(int64(len(doc.Mods))) + " mods for players"
		if len(mrpack) > 0 {
			detail += ", modpack file of " + itoa(int64(len(mrpack))) + " bytes"
		}
		return audit(ctx, tx, now, actor, "server.join_page", "#"+itoa(sv.ID)+" "+sv.Name, detail)
	})
	if err != nil {
		return nil, err
	}
	return s.JoinByServer(ctx, serverID)
}

// UnpublishJoin takes a server's join page away. A later page gets a new
// random name.
func (s *Store) UnpublishJoin(ctx context.Context, actor Actor, serverID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		sv, err := liveServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM server_joins WHERE server_id = ?", serverID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return audit(ctx, tx, s.nowMillis(), actor, "server.join_page_off", "#"+itoa(sv.ID)+" "+sv.Name, "")
	})
}

// JoinByServer returns a server's join page, or nil when it has none.
func (s *Store) JoinByServer(ctx context.Context, serverID int64) (*Join, error) {
	j, err := scanJoin(s.db.QueryRowContext(ctx, "SELECT "+joinCols+" FROM server_joins WHERE server_id = ?", serverID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return j, err
}

// PublicJoin is everything the public listener needs for one join page.
type PublicJoin struct {
	Join     *Join
	Server   *Server
	Settings Settings
	// Fresh is false when the server changed since the page was made.
	Fresh bool
	// Pack is the texture pack the server offers, or nil.
	Pack *ServerPack
}

// JoinByPublicID returns the join page with that random name. It is
// ErrNotFound when there is none, when the server was deleted, and when a
// parent has turned join pages off.
func (s *Store) JoinByPublicID(ctx context.Context, publicID string) (*PublicJoin, error) {
	if len(publicID) != 32 || strings.Trim(publicID, "0123456789abcdef") != "" {
		return nil, ErrNotFound
	}
	var out *PublicJoin
	err := s.tx(ctx, func(tx *sql.Tx) error {
		j, err := scanJoin(tx.QueryRowContext(ctx, "SELECT "+joinCols+" FROM server_joins WHERE public_id = ?", publicID))
		if err != nil {
			return err
		}
		sv, err := liveServer(ctx, tx, j.ServerID)
		if errors.Is(err, ErrServerDeleted) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		if !set.AllowJoinPages {
			return ErrNotFound
		}
		addons, err := serverAddons(ctx, tx, sv.ID)
		if err != nil {
			return err
		}
		pack, err := serverPack(ctx, tx, sv.ID)
		if err != nil {
			return err
		}
		out = &PublicJoin{Join: j, Server: sv, Settings: set, Fresh: j.Mark == JoinMark(sv, addons), Pack: pack}
		return nil
	})
	return out, err
}

// JoinModpack returns the modpack file of the join page with that random
// name. The caller has checked the page with JoinByPublicID.
func (s *Store) JoinModpack(ctx context.Context, publicID string) ([]byte, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT mrpack FROM server_joins WHERE public_id = ? AND mrpack IS NOT NULL", publicID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return data, err
}
