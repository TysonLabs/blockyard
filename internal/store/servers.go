package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Kind is the server software a Minecraft server runs.
type Kind string

const (
	KindPaper   Kind = "paper"
	KindFabric  Kind = "fabric"
	KindVanilla Kind = "vanilla"
)

// Kinds lists every kind, in the order pages show them.
var Kinds = []Kind{KindPaper, KindFabric, KindVanilla}

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool { return k == KindPaper || k == KindFabric || k == KindVanilla }

// Label is the name shown on pages.
func (k Kind) Label() string {
	switch k {
	case KindPaper:
		return "Paper"
	case KindFabric:
		return "Fabric"
	case KindVanilla:
		return "Vanilla"
	}
	return string(k)
}

// FullChat reports whether the kind is known to write private messages
// (/msg, /tell) to the server log as well as public chat. Only Paper does
// by default. The other kinds need a parent's permission.
func (k Kind) FullChat() bool { return k == KindPaper }

// Desired states of a server.
const (
	DesiredStopped = "stopped"
	DesiredRunning = "running"
)

// Server is one Minecraft server.
type Server struct {
	ID         int64
	Name       string
	Kind       Kind
	Version    string
	MemoryMB   int
	Port       int
	MOTD       string
	Difficulty string
	Mode       string
	MaxPlayers int
	AllowList  []string
	Operators  []string
	Desired    string
	CreatedBy  int64 // 0 = unknown
	CreatedAt  int64
	UpdatedAt  int64
	DeletedAt  int64 // 0 = live
	PurgedAt   int64 // 0 = the world still exists
}

// Deleted reports whether the server was deleted.
func (s *Server) Deleted() bool { return s.DeletedAt != 0 }

// ServerInput is what a person chooses for a server. Ports are assigned.
type ServerInput struct {
	Name       string
	Kind       Kind
	Version    string
	MemoryMB   int
	MOTD       string
	Difficulty string
	Mode       string
	MaxPlayers int
	AllowList  []string
	Operators  []string
}

// Refusals a person should read.
var (
	ErrBadServerName      = errors.New("the server name must be 3 to 40 characters: letters, digits, spaces and - _ ' ! .")
	ErrServerNameTaken    = errors.New("another server already has that name")
	ErrBadKind            = errors.New("that is not a server type Blockyard knows")
	ErrKindNotAllowed     = errors.New("that server type does not log private messages, and a parent has not allowed such types")
	ErrBadVersion         = errors.New("the version must be LATEST or a Minecraft version such as 1.21.4")
	ErrBadMemory          = errors.New("the memory is outside the limit a parent set")
	ErrBadMOTD            = errors.New("the message of the day must be at most 59 characters on one line")
	ErrBadGameRule        = errors.New("the difficulty, game mode or player count is not valid")
	ErrBadPlayerName      = errors.New("a player name is not valid: use the Java Edition name, 3 to 16 letters, digits or _")
	ErrTooManyPlayers     = errors.New("a list has more than 100 player names")
	ErrOperatorNotAllowed = errors.New("every operator must also be in the list of players who may join")
	ErrEULA               = errors.New("a parent must accept the Minecraft EULA in Settings first")
	ErrServerLimit        = errors.New("the limit on the number of servers is reached")
	ErrRunningLimit       = errors.New("the limit on servers running at once is reached: stop one first")
	ErrNoFreePort         = errors.New("no network port is free: a parent can widen the port range in Settings")
	ErrServerDeleted      = errors.New("that server was deleted")
	ErrNotDeleted         = errors.New("that server is not deleted")
	ErrPurged             = errors.New("that server's world was already deleted")
	ErrNotRunning         = errors.New("the server is not running, so it cannot be restarted")
)

var (
	serverNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _'!.-]{1,38}[A-Za-z0-9!.]$`)
	versionRE    = regexp.MustCompile(`^[0-9]{1,2}(?:\.[0-9]{1,3}){1,2}$`)
	playerRE     = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)
)

// MaxPlayerNames caps the allow list and the operator list.
const MaxPlayerNames = 100

// NormalizePlayers trims, validates and de-duplicates player names, keeping
// their order. Minecraft names compare without case.
func NormalizePlayers(names []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if !playerRE.MatchString(n) {
			return nil, ErrBadPlayerName
		}
		k := strings.ToLower(n)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, n)
	}
	if len(out) > MaxPlayerNames {
		return nil, ErrTooManyPlayers
	}
	return out, nil
}

// normalize checks the fields that do not depend on the settings.
func (in *ServerInput) normalize() error {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	if !serverNameRE.MatchString(in.Name) {
		return ErrBadServerName
	}
	if !in.Kind.Valid() {
		return ErrBadKind
	}
	in.Version = strings.ToUpper(strings.TrimSpace(in.Version))
	if in.Version != "LATEST" && !versionRE.MatchString(in.Version) {
		return ErrBadVersion
	}
	in.MOTD = strings.TrimSpace(in.MOTD)
	if len([]rune(in.MOTD)) > 59 {
		return ErrBadMOTD
	}
	for _, r := range in.MOTD {
		// The message goes into an environment variable and a properties
		// file: one line of plain printable text only.
		if r < 0x20 || r == 0x7f || r == '\\' || r == '$' || r == '§' {
			return ErrBadMOTD
		}
	}
	switch in.Difficulty {
	case "peaceful", "easy", "normal", "hard":
	default:
		return ErrBadGameRule
	}
	switch in.Mode {
	case "survival", "creative", "adventure":
	default:
		return ErrBadGameRule
	}
	if in.MaxPlayers < 1 || in.MaxPlayers > 100 {
		return ErrBadGameRule
	}
	var err error
	if in.AllowList, err = NormalizePlayers(in.AllowList); err != nil {
		return err
	}
	if in.Operators, err = NormalizePlayers(in.Operators); err != nil {
		return err
	}
	// Minecraft lets an operator join past the allow list. Requiring each
	// operator on the allow list keeps that list the whole truth about who
	// can join.
	allowed := map[string]bool{}
	for _, n := range in.AllowList {
		allowed[strings.ToLower(n)] = true
	}
	for _, n := range in.Operators {
		if !allowed[strings.ToLower(n)] {
			return ErrOperatorNotAllowed
		}
	}
	return nil
}

// checkAgainst checks the fields the settings limit.
func (in *ServerInput) checkAgainst(set Settings) error {
	if !in.Kind.FullChat() && !set.AllowPartialChat {
		return ErrKindNotAllowed
	}
	if in.MemoryMB < MinMemoryMB || in.MemoryMB > set.MaxMemoryMB {
		return ErrBadMemory
	}
	return nil
}

const serverCols = `id, name, kind, version, memory_mb, port, motd, difficulty, mode,
	max_players, allow_list, operators, desired, coalesce(created_by, 0), created_at, updated_at,
	coalesce(deleted_at, 0), coalesce(purged_at, 0)`

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func scanServer(row interface{ Scan(...any) error }) (*Server, error) {
	var v Server
	var kind, allow, ops string
	if err := row.Scan(&v.ID, &v.Name, &kind, &v.Version, &v.MemoryMB, &v.Port, &v.MOTD,
		&v.Difficulty, &v.Mode, &v.MaxPlayers, &allow, &ops, &v.Desired, &v.CreatedBy, &v.CreatedAt, &v.UpdatedAt,
		&v.DeletedAt, &v.PurgedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	v.Kind = Kind(kind)
	v.AllowList, v.Operators = splitLines(allow), splitLines(ops)
	return &v, nil
}

// ServerByID returns a server, deleted or not.
func (s *Store) ServerByID(ctx context.Context, id int64) (*Server, error) {
	return scanServer(s.db.QueryRowContext(ctx, "SELECT "+serverCols+" FROM servers WHERE id = ?", id))
}

// ListServers returns the live servers by name, or with deleted = true the
// deleted ones, newest deletion first.
func (s *Store) ListServers(ctx context.Context, deleted bool) ([]*Server, error) {
	q := "SELECT " + serverCols + " FROM servers WHERE deleted_at IS NULL ORDER BY name COLLATE NOCASE, id"
	if deleted {
		q = "SELECT " + serverCols + " FROM servers WHERE deleted_at IS NOT NULL ORDER BY deleted_at DESC, id DESC"
	}
	res, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []*Server
	for res.Next() {
		v, err := scanServer(res)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, res.Err()
}

// freePort returns the lowest port in [first, first+count) that no live
// server other than skipID holds.
func freePort(ctx context.Context, tx *sql.Tx, first, count int, skipID int64) (int, error) {
	res, err := tx.QueryContext(ctx, "SELECT port FROM servers WHERE deleted_at IS NULL AND id <> ?", skipID)
	if err != nil {
		return 0, err
	}
	defer res.Close()
	used := map[int]bool{}
	for res.Next() {
		var p int
		if err := res.Scan(&p); err != nil {
			return 0, err
		}
		used[p] = true
	}
	if err := res.Err(); err != nil {
		return 0, err
	}
	for p := first; p < first+count; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, ErrNoFreePort
}

func nameTaken(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") && strings.Contains(err.Error(), "servers.name")
}

func auditTarget(id int64, name string) string { return fmt.Sprintf("#%d %s", id, name) }

// CreateServer adds a server inside the parent's limits. The limit checks,
// the port choice, the insert and the audit row are one transaction.
func (s *Store) CreateServer(ctx context.Context, actor Actor, in ServerInput) (*Server, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		if !set.EULAAccepted {
			return ErrEULA
		}
		if err := in.checkAgainst(set); err != nil {
			return err
		}
		var live int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM servers WHERE deleted_at IS NULL").Scan(&live); err != nil {
			return err
		}
		if live >= set.MaxServers {
			return ErrServerLimit
		}
		port, err := freePort(ctx, tx, set.PortFirst, set.PortCount, 0)
		if err != nil {
			return err
		}
		now := s.nowMillis()
		var createdBy any
		if actor.ID != 0 {
			createdBy = actor.ID
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO servers
			(name, kind, version, memory_mb, port, motd, difficulty, mode, max_players,
			 allow_list, operators, desired, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'stopped', ?, ?, ?)`,
			in.Name, string(in.Kind), in.Version, in.MemoryMB, port, in.MOTD,
			in.Difficulty, in.Mode, in.MaxPlayers, strings.Join(in.AllowList, "\n"), strings.Join(in.Operators, "\n"),
			createdBy, now, now)
		if nameTaken(err) {
			return ErrServerNameTaken
		}
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "server.create", auditTarget(id, in.Name),
			fmt.Sprintf("type=%s version=%s memory=%dMB port=%d", in.Kind, in.Version, in.MemoryMB, port))
	})
	if err != nil {
		return nil, err
	}
	return s.ServerByID(ctx, id)
}

// liveServer reads a server that must not be deleted.
func liveServer(ctx context.Context, tx *sql.Tx, id int64) (*Server, error) {
	v, err := scanServer(tx.QueryRowContext(ctx, "SELECT "+serverCols+" FROM servers WHERE id = ?", id))
	if err != nil {
		return nil, err
	}
	if v.Deleted() {
		return nil, ErrServerDeleted
	}
	return v, nil
}

// UpdateServer changes a server's choices. A running server keeps its old
// choices until it next starts. The Java port never changes.
func (s *Store) UpdateServer(ctx context.Context, actor Actor, id int64, in ServerInput) (*Server, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := liveServer(ctx, tx, id)
		if err != nil {
			return err
		}
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		// An unchanged type stays valid even after a parent tightened the
		// rule; a change of type must pass it.
		if in.Kind != cur.Kind && !in.Kind.FullChat() && !set.AllowPartialChat {
			return ErrKindNotAllowed
		}
		if in.MemoryMB < MinMemoryMB || (in.MemoryMB > set.MaxMemoryMB && in.MemoryMB != cur.MemoryMB) {
			return ErrBadMemory
		}
		now := s.nowMillis()
		_, err = tx.ExecContext(ctx, `UPDATE servers SET name = ?, kind = ?, version = ?, memory_mb = ?,
			motd = ?, difficulty = ?, mode = ?, max_players = ?, allow_list = ?, operators = ?, updated_at = ?
			WHERE id = ?`,
			in.Name, string(in.Kind), in.Version, in.MemoryMB, in.MOTD,
			in.Difficulty, in.Mode, in.MaxPlayers, strings.Join(in.AllowList, "\n"), strings.Join(in.Operators, "\n"), now, id)
		if nameTaken(err) {
			return ErrServerNameTaken
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "server.change", auditTarget(id, in.Name),
			fmt.Sprintf("type=%s version=%s memory=%dMB allow=%d ops=%d", in.Kind, in.Version, in.MemoryMB,
				len(in.AllowList), len(in.Operators)))
	})
	if err != nil {
		return nil, err
	}
	return s.ServerByID(ctx, id)
}

// SetDesired records that a server should run or stop. Starting checks the
// EULA and the running limit in the same transaction as the change, so two
// starts at once cannot both pass the limit.
func (s *Store) SetDesired(ctx context.Context, actor Actor, id int64, desired string) (*Server, error) {
	if desired != DesiredRunning && desired != DesiredStopped {
		return nil, errors.New("unknown desired state")
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := liveServer(ctx, tx, id)
		if err != nil {
			return err
		}
		if desired == DesiredRunning && cur.Desired != DesiredRunning {
			set, err := readSettings(ctx, tx)
			if err != nil {
				return err
			}
			if !set.EULAAccepted {
				return ErrEULA
			}
			var running int
			if err := tx.QueryRowContext(ctx,
				"SELECT count(*) FROM servers WHERE deleted_at IS NULL AND desired = 'running' AND id <> ?", id).Scan(&running); err != nil {
				return err
			}
			if running >= set.MaxRunning {
				return ErrRunningLimit
			}
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE servers SET desired = ?, updated_at = ? WHERE id = ?", desired, now, id); err != nil {
			return err
		}
		action := "server.stop"
		if desired == DesiredRunning {
			action = "server.start"
		}
		return audit(ctx, tx, now, actor, action, auditTarget(id, cur.Name), "")
	})
	if err != nil {
		return nil, err
	}
	return s.ServerByID(ctx, id)
}

// AuditRestart records a restart request. It refuses a server that is not
// meant to run, and changes nothing else.
func (s *Store) AuditRestart(ctx context.Context, actor Actor, id int64) (*Server, error) {
	var out *Server
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := liveServer(ctx, tx, id)
		if err != nil {
			return err
		}
		if cur.Desired != DesiredRunning {
			return ErrNotRunning
		}
		out = cur
		return audit(ctx, tx, s.nowMillis(), actor, "server.restart", auditTarget(id, cur.Name), "")
	})
	return out, err
}

// DeleteServer marks a server deleted and stopped. Its name and port become
// free. Its world stays until a parent purges it.
func (s *Store) DeleteServer(ctx context.Context, actor Actor, id int64) (*Server, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := liveServer(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx,
			"UPDATE servers SET deleted_at = ?, desired = 'stopped', updated_at = ? WHERE id = ?", now, now, id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "server.delete", auditTarget(id, cur.Name), "world kept")
	})
	if err != nil {
		return nil, err
	}
	return s.ServerByID(ctx, id)
}

// RestoreServer brings a deleted server back, stopped, with a newly assigned
// port. It is refused when the world was purged, the name is in use again,
// or a limit is reached.
func (s *Store) RestoreServer(ctx context.Context, actor Actor, id int64) (*Server, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := scanServer(tx.QueryRowContext(ctx, "SELECT "+serverCols+" FROM servers WHERE id = ?", id))
		if err != nil {
			return err
		}
		if !cur.Deleted() {
			return ErrNotDeleted
		}
		if cur.PurgedAt != 0 {
			return ErrPurged
		}
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		var live int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM servers WHERE deleted_at IS NULL").Scan(&live); err != nil {
			return err
		}
		if live >= set.MaxServers {
			return ErrServerLimit
		}
		port, err := freePort(ctx, tx, set.PortFirst, set.PortCount, id)
		if err != nil {
			return err
		}
		now := s.nowMillis()
		_, err = tx.ExecContext(ctx, "UPDATE servers SET deleted_at = NULL, port = ?, updated_at = ? WHERE id = ?", port, now, id)
		if nameTaken(err) {
			return ErrServerNameTaken
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "server.restore", auditTarget(id, cur.Name), fmt.Sprintf("port=%d", port))
	})
	if err != nil {
		return nil, err
	}
	return s.ServerByID(ctx, id)
}

// MarkPurged records that a deleted server's world was removed for good.
// The caller removes the world first; calling again is refused.
func (s *Store) MarkPurged(ctx context.Context, actor Actor, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		cur, err := scanServer(tx.QueryRowContext(ctx, "SELECT "+serverCols+" FROM servers WHERE id = ?", id))
		if err != nil {
			return err
		}
		if !cur.Deleted() {
			return ErrNotDeleted
		}
		if cur.PurgedAt != 0 {
			return ErrPurged
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE servers SET purged_at = ?, updated_at = ? WHERE id = ?", now, now, id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "server.purge", auditTarget(id, cur.Name), "world deleted")
	})
}
