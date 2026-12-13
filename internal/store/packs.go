package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

// Resource packs ("texture packs"). Players' games download a pack and
// show its pictures and play its sounds, so a pack that a server manager
// imports waits for a parent. A parent's own import is approved at once.

// Pack states.
const (
	PackPending  = "pending"
	PackApproved = "approved"
	PackDeclined = "declined"
	PackRetired  = "retired"
)

// Limits of the pack library.
const (
	MaxPacks        = 100
	MaxPendingPacks = 10
)

// Pack is one resource pack file.
type Pack struct {
	ID          int64
	Name        string
	Description string
	Format      int
	MinFormat   int
	MaxFormat   int
	Source      string
	SHA1        string
	SHA256      string
	Size        int64
	Files       int
	Status      string
	CreatedBy   int64
	CreatedName string
	DecidedName string
	CreatedAt   int64
	DecidedAt   int64
}

// Live reports whether the pack's file is still needed.
func (p *Pack) Live() bool { return p.Status == PackPending || p.Status == PackApproved }

// Refusals of the pack library.
var (
	ErrBadPackName     = errors.New("give the pack a name of 1 to 60 characters")
	ErrBadPackFile     = errors.New("that pack file cannot be used: its size or checksum is not acceptable")
	ErrPackExists      = errors.New("that exact pack file is already in the library or waiting for a parent")
	ErrTooManyPending  = errors.New("too many packs are waiting for a parent; wait until some are decided")
	ErrPackLibraryFull = errors.New("the pack library is full; a parent can take packs out")
	ErrPackNotPending  = errors.New("that pack was already decided")
)

var (
	sha1RE64 = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidPackSum reports whether s can name a stored pack file.
func ValidPackSum(s string) bool { return sha256RE.MatchString(s) }

const packCols = "id, name, description, format, min_format, max_format, source, sha1, sha256, size, files, status, coalesce(created_by, 0), created_name, decided_name, created_at, coalesce(decided_at, 0)"

func scanPack(row interface{ Scan(...any) error }) (*Pack, error) {
	var p Pack
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Format, &p.MinFormat, &p.MaxFormat, &p.Source, &p.SHA1, &p.SHA256, &p.Size, &p.Files,
		&p.Status, &p.CreatedBy, &p.CreatedName, &p.DecidedName, &p.CreatedAt, &p.DecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// NewPack is a checked pack file that is already in the pack folder.
type NewPack struct {
	Name        string
	Description string
	Format      int
	MinFormat   int
	MaxFormat   int
	SHA1        string
	SHA256      string
	Size        int64
	Files       int
	// MaxBytes is the caller's file size limit.
	MaxBytes int64
}

// ImportPack adds an imported pack. It is approved at once when a parent
// sends it, and waits for a parent otherwise. The role is read inside the
// transaction, not taken from the caller.
func (s *Store) ImportPack(ctx context.Context, actor Actor, in NewPack) (*Pack, error) {
	in.Name = oneLine(in.Name, 60)
	in.Description = oneLine(in.Description, 200)
	if in.Name == "" {
		return nil, ErrBadPackName
	}
	if !sha1RE64.MatchString(in.SHA1) || !sha256RE.MatchString(in.SHA256) || in.Size <= 0 || in.Size > in.MaxBytes || in.Files <= 0 ||
		in.Format < 0 || in.MinFormat < 0 || in.MaxFormat < 0 {
		return nil, ErrBadPackFile
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var role string
		var disabled bool
		if err := tx.QueryRowContext(ctx, "SELECT role, disabled FROM users WHERE id = ?", actor.ID).Scan(&role, &disabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if disabled {
			return ErrNotFound
		}
		var live, pending, same int
		if err := tx.QueryRowContext(ctx, `SELECT
			  coalesce(sum(status IN ('pending','approved')), 0),
			  coalesce(sum(status = 'pending'), 0),
			  coalesce(sum(status IN ('pending','approved') AND sha256 = ?), 0) FROM packs`, in.SHA256).Scan(&live, &pending, &same); err != nil {
			return err
		}
		status := PackPending
		if role == string(RoleParent) {
			status = PackApproved
		}
		switch {
		case same > 0:
			return ErrPackExists
		case live >= MaxPacks:
			return ErrPackLibraryFull
		case status == PackPending && pending >= MaxPendingPacks:
			return ErrTooManyPending
		}
		now := s.nowMillis()
		var decided any
		decidedName := ""
		if status == PackApproved {
			decided, decidedName = now, actor.Name
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO packs (name, description, format, min_format, max_format, source, sha1, sha256, size, files,
			  status, created_by, created_name, decided_name, created_at, decided_at) VALUES (?, ?, ?, ?, ?, 'import', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.Name, in.Description, in.Format, in.MinFormat, in.MaxFormat, in.SHA1, in.SHA256, in.Size, in.Files, status, actor.ID, actor.Name, decidedName, now, decided)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		detail := itoa(in.Size) + " bytes, " + itoa(int64(in.Files)) + " files, sha1 " + in.SHA1
		if status == PackApproved {
			detail += "; approved at once (sent by a parent)"
		} else {
			detail += "; waits for a parent"
		}
		return audit(ctx, tx, now, actor, "pack.import", "#"+itoa(id)+" "+in.Name, detail)
	})
	if err != nil {
		return nil, err
	}
	return s.PackByID(ctx, id)
}

// PackByID returns one pack in any state, or ErrNotFound.
func (s *Store) PackByID(ctx context.Context, id int64) (*Pack, error) {
	return scanPack(s.db.QueryRowContext(ctx, "SELECT "+packCols+" FROM packs WHERE id = ?", id))
}

// ListPacks returns the packs in one state: by name for the library,
// newest first otherwise (at most 20 for the decided ones).
func (s *Store) ListPacks(ctx context.Context, status string) ([]*Pack, error) {
	q := "SELECT " + packCols + " FROM packs WHERE status = ? ORDER BY created_at DESC, id DESC LIMIT 20"
	if status == PackApproved {
		q = "SELECT " + packCols + " FROM packs WHERE status = ? ORDER BY name COLLATE NOCASE, id"
	}
	rows, err := s.db.QueryContext(ctx, q, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Pack
	for rows.Next() {
		p, err := scanPack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PackFileInUse reports whether a live pack still needs the stored file.
func (s *Store) PackFileInUse(ctx context.Context, sha256 string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM packs WHERE sha256 = ? AND status IN ('pending','approved')", sha256).Scan(&n)
	return n > 0, err
}

func (s *Store) decidePack(ctx context.Context, actor Actor, id int64, from, to, action string) (*Pack, error) {
	var out *Pack
	err := s.tx(ctx, func(tx *sql.Tx) error {
		p, err := scanPack(tx.QueryRowContext(ctx, "SELECT "+packCols+" FROM packs WHERE id = ?", id))
		if err != nil {
			return err
		}
		if p.Status != from {
			if from == PackPending {
				return ErrPackNotPending
			}
			out = p
			return nil // retiring what is not in the library changes nothing
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE packs SET status = ?, decided_name = ?, decided_at = ? WHERE id = ?", to, actor.Name, now, id); err != nil {
			return err
		}
		p.Status, p.DecidedName, p.DecidedAt = to, actor.Name, now
		out = p
		return audit(ctx, tx, now, actor, action, "#"+itoa(id)+" "+p.Name, "sent by "+p.CreatedName+", sha1 "+p.SHA1)
	})
	return out, err
}

// ApprovePack puts a waiting pack in the library.
func (s *Store) ApprovePack(ctx context.Context, actor Actor, id int64) (*Pack, error) {
	return s.decidePack(ctx, actor, id, PackPending, PackApproved, "pack.approve")
}

// DeclinePack refuses a waiting pack. The caller removes its file.
func (s *Store) DeclinePack(ctx context.Context, actor Actor, id int64) (*Pack, error) {
	return s.decidePack(ctx, actor, id, PackPending, PackDeclined, "pack.decline")
}

// RetirePack takes a pack out of the library. The caller removes its file.
func (s *Store) RetirePack(ctx context.Context, actor Actor, id int64) (*Pack, error) {
	return s.decidePack(ctx, actor, id, PackApproved, PackRetired, "pack.retire")
}
