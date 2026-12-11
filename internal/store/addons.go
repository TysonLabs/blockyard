package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Loader is what an add-on file is made for.
type Loader string

const (
	LoaderPaper  Loader = "paper"  // a plugin
	LoaderFabric Loader = "fabric" // a mod
)

// LoaderOf is the loader a server kind uses, or "" for a kind that takes
// no add-ons.
func LoaderOf(k Kind) Loader {
	switch k {
	case KindPaper:
		return LoaderPaper
	case KindFabric:
		return LoaderFabric
	}
	return ""
}

// Valid reports whether l is a known loader.
func (l Loader) Valid() bool { return l == LoaderPaper || l == LoaderFabric }

// Noun is what a file for this loader is called.
func (l Loader) Noun() string {
	if l == LoaderFabric {
		return "mod"
	}
	return "plugin"
}

// AddonFile describes one exact file of one version of a project.
type AddonFile struct {
	ProjectID     string
	VersionID     string
	Slug          string
	Title         string
	Author        string
	License       string
	VersionNumber string
	Loader        Loader
	GameVersions  []string
	Filename      string
	SHA512        string // lower-case hex
	Size          int64
}

// Addon is a library entry.
type Addon struct {
	ID int64
	AddonFile
	ApprovedBy string
	CreatedAt  int64
	RetiredAt  int64 // 0 = in the library
}

// ContainerName is the file name the add-on has inside a server. The id
// keeps two add-ons with the same file name apart.
func (a *Addon) ContainerName() string { return "by" + itoa(a.ID) + "-" + a.Filename }

// AddonRequest is what a server manager asked a parent for.
type AddonRequest struct {
	ID int64
	AddonFile
	Summary       string
	Downloads     int64
	URL           string
	Reason        string
	RequestedBy   int64
	RequestedName string
	Status        string // pending, approved, declined
	DecidedName   string
	DecidedAt     int64
	AddonID       int64
	CreatedAt     int64
}

// Limits of the library.
const (
	MaxAddonBytes      = 64 << 20
	MaxLibraryAddons   = 500
	MaxPendingRequests = 50
	MaxServerAddons    = 40
)

// Add-on refusals. Their text is shown to the person.
var (
	ErrBadAddon         = errors.New("that add-on file cannot be used: its name, size or checksum is not acceptable")
	ErrBadReason        = errors.New("say in one or two sentences why you want it (at most 300 characters)")
	ErrAlreadyInLibrary = errors.New("that version is already in the library")
	ErrAlreadyAsked     = errors.New("somebody already asked for that version; a parent has not decided yet")
	ErrTooManyRequests  = errors.New("too many requests are waiting for a parent; wait until some are decided")
	ErrLibraryFull      = errors.New("the library is full")
	ErrNotPending       = errors.New("that request was already decided")
	ErrAddonRetired     = errors.New("that add-on is no longer in the library")
	ErrWrongLoader      = errors.New("that add-on does not fit this type of server")
	ErrTooManyAddons    = errors.New("this server already has the most add-ons it can have")
)

var (
	modrinthIDRE = regexp.MustCompile(`^[A-Za-z0-9]{4,16}$`)
	addonFileRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,120}\.jar$`)
	sha512RE     = regexp.MustCompile(`^[0-9a-f]{128}$`)
	gameVerRE    = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,23}$`)
)

// ValidModrinthID reports whether s looks like a Modrinth project or version id.
func ValidModrinthID(s string) bool { return modrinthIDRE.MatchString(s) }

// clean bounds the text fields, which come from a public catalogue and are
// shown on pages, and checks the fields that reach a container.
func (f *AddonFile) clean() error {
	if !modrinthIDRE.MatchString(f.ProjectID) || !modrinthIDRE.MatchString(f.VersionID) ||
		!f.Loader.Valid() || !addonFileRE.MatchString(f.Filename) || !sha512RE.MatchString(f.SHA512) ||
		f.Size <= 0 || f.Size > MaxAddonBytes {
		return ErrBadAddon
	}
	f.Slug = oneLine(f.Slug, 80)
	f.Title = oneLine(f.Title, 120)
	f.Author = oneLine(f.Author, 80)
	f.License = oneLine(f.License, 60)
	f.VersionNumber = oneLine(f.VersionNumber, 60)
	if f.Title == "" {
		return ErrBadAddon
	}
	var vs []string
	for _, v := range f.GameVersions {
		if gameVerRE.MatchString(v) && len(vs) < 200 {
			vs = append(vs, v)
		}
	}
	f.GameVersions = vs
	return nil
}

// oneLine makes catalogue text a single bounded line.
func oneLine(s string, max int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }), " ")
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut]
	}
	return s
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

const addonCols = "id, project_id, version_id, slug, title, author, license, version_number, loader, game_versions, filename, sha512, size, approved_by, created_at, coalesce(retired_at, 0)"

func scanAddon(row interface{ Scan(...any) error }) (*Addon, error) {
	var a Addon
	var loader, versions string
	err := row.Scan(&a.ID, &a.ProjectID, &a.VersionID, &a.Slug, &a.Title, &a.Author, &a.License, &a.VersionNumber,
		&loader, &versions, &a.Filename, &a.SHA512, &a.Size, &a.ApprovedBy, &a.CreatedAt, &a.RetiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.Loader = Loader(loader)
	if versions != "" {
		a.GameVersions = strings.Split(versions, ",")
	}
	return &a, nil
}

const requestCols = "id, project_id, version_id, slug, title, author, license, summary, downloads, version_number, loader, game_versions, filename, sha512, size, url, reason, coalesce(requested_by, 0), requested_name, status, decided_name, coalesce(decided_at, 0), coalesce(addon_id, 0), created_at"

func scanRequest(row interface{ Scan(...any) error }) (*AddonRequest, error) {
	var r AddonRequest
	var loader, versions string
	err := row.Scan(&r.ID, &r.ProjectID, &r.VersionID, &r.Slug, &r.Title, &r.Author, &r.License, &r.Summary, &r.Downloads,
		&r.VersionNumber, &loader, &versions, &r.Filename, &r.SHA512, &r.Size, &r.URL, &r.Reason, &r.RequestedBy,
		&r.RequestedName, &r.Status, &r.DecidedName, &r.DecidedAt, &r.AddonID, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Loader = Loader(loader)
	if versions != "" {
		r.GameVersions = strings.Split(versions, ",")
	}
	return &r, nil
}

// NewAddonRequest is the input of RequestAddon. The caller fills it from
// the catalogue's own answer, never from what a browser sent.
type NewAddonRequest struct {
	AddonFile
	Summary   string
	Downloads int64
	URL       string
	Reason    string
}

// RequestAddon records that actor asks a parent for an add-on.
func (s *Store) RequestAddon(ctx context.Context, actor Actor, in NewAddonRequest) (*AddonRequest, error) {
	if err := in.AddonFile.clean(); err != nil {
		return nil, err
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" || utf8.RuneCountInString(in.Reason) > 300 || strings.ContainsFunc(in.Reason, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\r' }) {
		return nil, ErrBadReason
	}
	in.Reason = strings.Join(strings.Fields(in.Reason), " ")
	in.Summary = oneLine(in.Summary, 300)
	if len(in.URL) > 500 {
		return nil, ErrBadAddon
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM addons WHERE version_id = ? AND loader = ? AND retired_at IS NULL", in.VersionID, string(in.Loader)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrAlreadyInLibrary
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM addon_requests WHERE version_id = ? AND loader = ? AND status = 'pending'", in.VersionID, string(in.Loader)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrAlreadyAsked
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM addon_requests WHERE status = 'pending'").Scan(&n); err != nil {
			return err
		}
		if n >= MaxPendingRequests {
			return ErrTooManyRequests
		}
		now := s.nowMillis()
		var by any
		if actor.ID != 0 {
			by = actor.ID
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO addon_requests
			(project_id, version_id, slug, title, author, license, summary, downloads, version_number, loader, game_versions,
			 filename, sha512, size, url, reason, requested_by, requested_name, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?)`,
			in.ProjectID, in.VersionID, in.Slug, in.Title, in.Author, in.License, in.Summary, in.Downloads, in.VersionNumber,
			string(in.Loader), strings.Join(in.GameVersions, ","), in.Filename, in.SHA512, in.Size, in.URL, in.Reason, by, actor.Name, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "addon.request", "#"+itoa(id)+" "+in.Title+" "+in.VersionNumber, string(in.Loader))
	})
	if err != nil {
		return nil, err
	}
	return s.AddonRequestByID(ctx, id)
}

// AddonRequestByID returns one request or ErrNotFound.
func (s *Store) AddonRequestByID(ctx context.Context, id int64) (*AddonRequest, error) {
	return scanRequest(s.db.QueryRowContext(ctx, "SELECT "+requestCols+" FROM addon_requests WHERE id = ?", id))
}

// ListAddonRequests returns the pending requests, oldest first, or with
// pending = false the 50 newest decided ones.
func (s *Store) ListAddonRequests(ctx context.Context, pending bool) ([]*AddonRequest, error) {
	q := "SELECT " + requestCols + " FROM addon_requests WHERE status = 'pending' ORDER BY id"
	if !pending {
		q = "SELECT " + requestCols + " FROM addon_requests WHERE status <> 'pending' ORDER BY decided_at DESC, id DESC LIMIT 50"
	}
	res, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []*AddonRequest
	for res.Next() {
		r, err := scanRequest(res)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, res.Err()
}

// ApproveAddonRequest puts the requested file in the library. The caller
// has already stored the file and checked its checksum; got is what it
// measured. A request that was decided meanwhile is refused.
func (s *Store) ApproveAddonRequest(ctx context.Context, actor Actor, id int64, gotSHA512 string, gotSize int64) (*Addon, error) {
	var addonID int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		r, err := scanRequest(tx.QueryRowContext(ctx, "SELECT "+requestCols+" FROM addon_requests WHERE id = ?", id))
		if err != nil {
			return err
		}
		if r.Status != "pending" {
			return ErrNotPending
		}
		if gotSHA512 != r.SHA512 || gotSize != r.Size {
			return ErrBadAddon
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM addons WHERE retired_at IS NULL").Scan(&n); err != nil {
			return err
		}
		if n >= MaxLibraryAddons {
			return ErrLibraryFull
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM addons WHERE version_id = ? AND loader = ? AND retired_at IS NULL", r.VersionID, string(r.Loader)).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrAlreadyInLibrary
		}
		now := s.nowMillis()
		res, err := tx.ExecContext(ctx, `INSERT INTO addons
			(project_id, version_id, slug, title, author, license, version_number, loader, game_versions, filename, sha512, size, approved_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ProjectID, r.VersionID, r.Slug, r.Title, r.Author, r.License, r.VersionNumber, string(r.Loader),
			strings.Join(r.GameVersions, ","), r.Filename, r.SHA512, r.Size, actor.Name, now)
		if err != nil {
			return err
		}
		if addonID, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE addon_requests SET status = 'approved', decided_name = ?, decided_at = ?, addon_id = ? WHERE id = ?",
			actor.Name, now, addonID, id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "addon.approve", "#"+itoa(addonID)+" "+r.Title+" "+r.VersionNumber, "asked by "+r.RequestedName)
	})
	if err != nil {
		return nil, err
	}
	return s.AddonByID(ctx, addonID)
}

// DeclineAddonRequest refuses a pending request.
func (s *Store) DeclineAddonRequest(ctx context.Context, actor Actor, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, err := scanRequest(tx.QueryRowContext(ctx, "SELECT "+requestCols+" FROM addon_requests WHERE id = ?", id))
		if err != nil {
			return err
		}
		if r.Status != "pending" {
			return ErrNotPending
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE addon_requests SET status = 'declined', decided_name = ?, decided_at = ? WHERE id = ?", actor.Name, now, id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "addon.decline", "#"+itoa(id)+" "+r.Title+" "+r.VersionNumber, "asked by "+r.RequestedName)
	})
}

// AddonByID returns one library entry, retired or not, or ErrNotFound.
func (s *Store) AddonByID(ctx context.Context, id int64) (*Addon, error) {
	return scanAddon(s.db.QueryRowContext(ctx, "SELECT "+addonCols+" FROM addons WHERE id = ?", id))
}

func listAddons(ctx context.Context, q querier, query string, args ...any) ([]*Addon, error) {
	res, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []*Addon
	for res.Next() {
		a, err := scanAddon(res)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, res.Err()
}

// ListAddons returns the library by title.
func (s *Store) ListAddons(ctx context.Context) ([]*Addon, error) {
	return listAddons(ctx, s.db, "SELECT "+addonCols+" FROM addons WHERE retired_at IS NULL ORDER BY title COLLATE NOCASE, id")
}

// RetireAddon takes an entry out of the library and off every server. A
// running server keeps the file until it next starts.
func (s *Store) RetireAddon(ctx context.Context, actor Actor, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		a, err := scanAddon(tx.QueryRowContext(ctx, "SELECT "+addonCols+" FROM addons WHERE id = ?", id))
		if err != nil {
			return err
		}
		if a.RetiredAt != 0 {
			return nil
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE addons SET retired_at = ? WHERE id = ?", now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM server_addons WHERE addon_id = ?", id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "addon.retire", "#"+itoa(id)+" "+a.Title+" "+a.VersionNumber, "")
	})
}

// ServerAddons returns the library add-ons a server uses, by title.
func (s *Store) ServerAddons(ctx context.Context, serverID int64) ([]*Addon, error) {
	return serverAddons(ctx, s.db, serverID)
}

func serverAddons(ctx context.Context, q querier, serverID int64) ([]*Addon, error) {
	return listAddons(ctx, q, "SELECT "+addonCols+` FROM addons WHERE retired_at IS NULL
		AND loader = (SELECT CASE kind WHEN 'paper' THEN 'paper' WHEN 'fabric' THEN 'fabric' ELSE '' END FROM servers WHERE id = ?)
		AND id IN (SELECT addon_id FROM server_addons WHERE server_id = ?) ORDER BY title COLLATE NOCASE, id`, serverID, serverID)
}

// AddServerAddon puts a library add-on on a server. It applies at the
// server's next start.
func (s *Store) AddServerAddon(ctx context.Context, actor Actor, serverID, addonID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		sv, err := liveServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		a, err := scanAddon(tx.QueryRowContext(ctx, "SELECT "+addonCols+" FROM addons WHERE id = ?", addonID))
		if err != nil {
			return err
		}
		if a.RetiredAt != 0 {
			return ErrAddonRetired
		}
		if LoaderOf(sv.Kind) != a.Loader {
			return ErrWrongLoader
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM server_addons WHERE server_id = ? AND addon_id = ?", serverID, addonID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil // already on the server
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM server_addons WHERE server_id = ?", serverID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxServerAddons {
			return ErrTooManyAddons
		}
		now := s.nowMillis()
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO server_addons (server_id, addon_id, added_at) VALUES (?, ?, ?)", serverID, addonID, now)
		if err != nil {
			return err
		}
		if added, err := res.RowsAffected(); err != nil || added == 0 {
			return err
		}
		return audit(ctx, tx, now, actor, "server.addon_add", auditTarget(sv.ID, sv.Name), a.Title+" "+a.VersionNumber)
	})
}

// RemoveServerAddon takes an add-on off a server. It applies at the
// server's next start.
func (s *Store) RemoveServerAddon(ctx context.Context, actor Actor, serverID, addonID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		sv, err := liveServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM server_addons WHERE server_id = ? AND addon_id = ?", serverID, addonID)
		if err != nil {
			return err
		}
		if gone, err := res.RowsAffected(); err != nil || gone == 0 {
			return err
		}
		a, err := scanAddon(tx.QueryRowContext(ctx, "SELECT "+addonCols+" FROM addons WHERE id = ?", addonID))
		if err != nil {
			return err
		}
		title := a.Title + " " + a.VersionNumber
		return audit(ctx, tx, s.nowMillis(), actor, "server.addon_remove", auditTarget(sv.ID, sv.Name), title)
	})
}
