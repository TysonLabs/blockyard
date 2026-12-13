package store

import (
	"context"
	"database/sql"
	"errors"
)

// The pack creator. A project holds painted pictures; a build makes a
// library pack from them. A built pack needs no parent's approval: every
// file in it is a picture that Blockyard decoded and wrote again itself,
// at a path the game has.

// Limits of the creator.
const (
	MaxProjects        = 30
	MaxProjectTextures = 2500
	MaxTextureBytes    = 262144
)

// Refusals of the creator.
var (
	ErrBadProjectName  = errors.New("give the pack a name of 1 to 60 characters")
	ErrTooManyProjects = errors.New("there are too many packs in the creator; delete one first")
	ErrTooManyTextures = errors.New("this pack has too many painted pictures")
	ErrBadTexture      = errors.New("that picture cannot be saved")
	ErrNothingPainted  = errors.New("paint at least one picture first")
)

// Project is one pack in the creator.
type Project struct {
	ID          int64
	Name        string
	Description string
	Version     string
	Format      int
	PackID      int64 // the last build, or 0
	CreatedName string
	CreatedAt   int64
	UpdatedAt   int64
	// Painted is how many pictures are painted (set by the list and read
	// calls).
	Painted int
}

const projectCols = `p.id, p.name, p.description, p.version, p.format, coalesce(p.pack_id, 0), p.created_name, p.created_at, p.updated_at,
	(SELECT count(*) FROM pack_textures t WHERE t.project_id = p.id)`

func scanProject(row interface{ Scan(...any) error }) (*Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Version, &p.Format, &p.PackID, &p.CreatedName, &p.CreatedAt, &p.UpdatedAt, &p.Painted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func liveProject(ctx context.Context, q querier, id int64) (*Project, error) {
	return scanProject(q.QueryRowContext(ctx, "SELECT "+projectCols+" FROM pack_projects p WHERE p.id = ? AND p.deleted_at IS NULL", id))
}

// CreateProject starts a pack in the creator. version and format come
// from the game file of that version, which the caller read.
func (s *Store) CreateProject(ctx context.Context, actor Actor, name, description, version string, format int) (*Project, error) {
	name, description = oneLine(name, 60), oneLine(description, 120)
	if name == "" {
		return nil, ErrBadProjectName
	}
	if version == "" || len(version) > 20 || format <= 0 {
		return nil, ErrBadTexture
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pack_projects WHERE deleted_at IS NULL").Scan(&n); err != nil {
			return err
		}
		if n >= MaxProjects {
			return ErrTooManyProjects
		}
		now := s.nowMillis()
		var by any
		if actor.ID != 0 {
			by = actor.ID
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO pack_projects (name, description, version, format, created_by, created_name, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, name, description, version, format, by, actor.Name, now, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "creator.create", "#"+itoa(id)+" "+name, "Minecraft "+version)
	})
	if err != nil {
		return nil, err
	}
	return s.ProjectByID(ctx, id)
}

// ProjectByID returns a project that is not deleted, or ErrNotFound.
func (s *Store) ProjectByID(ctx context.Context, id int64) (*Project, error) {
	return liveProject(ctx, s.db, id)
}

// ListProjects returns the creator's packs, last changed first.
func (s *Store) ListProjects(ctx context.Context) ([]*Project, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+projectCols+" FROM pack_projects p WHERE p.deleted_at IS NULL ORDER BY p.updated_at DESC, p.id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteProject removes a pack from the creator with its painted
// pictures. A pack that was built from it stays in the library.
func (s *Store) DeleteProject(ctx context.Context, actor Actor, id int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		p, err := liveProject(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "DELETE FROM pack_textures WHERE project_id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pack_projects SET deleted_at = ?, updated_at = ? WHERE id = ?", now, now, id); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "creator.delete", "#"+itoa(id)+" "+p.Name, itoa(int64(p.Painted))+" painted pictures")
	})
}

// SaveTexture stores a painted picture. png is a PNG that the caller
// decoded and wrote again; path is a path of the game, which the caller
// checked against the game file.
func (s *Store) SaveTexture(ctx context.Context, projectID int64, path string, png []byte) error {
	if path == "" || len(path) > 200 || len(png) == 0 || len(png) > MaxTextureBytes {
		return ErrBadTexture
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return err
		}
		var n, has int
		if err := tx.QueryRowContext(ctx, "SELECT count(*), coalesce(sum(path = ?), 0) FROM pack_textures WHERE project_id = ?", path, projectID).Scan(&n, &has); err != nil {
			return err
		}
		if has == 0 && n >= MaxProjectTextures {
			return ErrTooManyTextures
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, `INSERT INTO pack_textures (project_id, path, png, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (project_id, path) DO UPDATE SET png = excluded.png, updated_at = excluded.updated_at`, projectID, path, png, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE pack_projects SET updated_at = ? WHERE id = ?", now, projectID)
		return err
	})
}

// ResetTexture drops a painted picture, so the game's own shows again.
func (s *Store) ResetTexture(ctx context.Context, projectID int64, path string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM pack_textures WHERE project_id = ? AND path = ?", projectID, path); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE pack_projects SET updated_at = ? WHERE id = ?", s.nowMillis(), projectID)
		return err
	})
}

// Texture returns a painted picture, or ErrNotFound.
func (s *Store) Texture(ctx context.Context, projectID int64, path string) ([]byte, error) {
	var png []byte
	err := s.db.QueryRowContext(ctx, `SELECT t.png FROM pack_textures t JOIN pack_projects p ON p.id = t.project_id
		WHERE t.project_id = ? AND t.path = ? AND p.deleted_at IS NULL`, projectID, path).Scan(&png)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return png, err
}

// PaintedTexture is one painted picture of a project.
type PaintedTexture struct {
	Path      string
	PNG       []byte // nil from PaintedPaths
	UpdatedAt int64
}

// Painted returns a project's painted pictures by path. withData false
// leaves the pictures out.
func (s *Store) Painted(ctx context.Context, projectID int64, withData bool) ([]PaintedTexture, error) {
	q := "SELECT path, x'', updated_at FROM pack_textures WHERE project_id = ? ORDER BY path"
	if withData {
		q = "SELECT path, png, updated_at FROM pack_textures WHERE project_id = ? ORDER BY path"
	}
	rows, err := s.db.QueryContext(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaintedTexture
	for rows.Next() {
		var t PaintedTexture
		if err := rows.Scan(&t.Path, &t.PNG, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RecordBuild puts a pack that was built from a project in the library,
// in place of the project's last build: servers that offered the old
// build offer the new one from their next start, and the old one is taken
// out. It returns the new pack and the old build's file name ("" if none)
// so the caller can delete that file.
func (s *Store) RecordBuild(ctx context.Context, actor Actor, projectID int64, in NewPack) (*Pack, string, error) {
	in.Name = oneLine(in.Name, 60)
	in.Description = oneLine(in.Description, 200)
	if in.Name == "" {
		return nil, "", ErrBadPackName
	}
	if !sha1RE64.MatchString(in.SHA1) || !sha256RE.MatchString(in.SHA256) || in.Size <= 0 || in.Size > in.MaxBytes || in.Files <= 0 || in.Format <= 0 {
		return nil, "", ErrBadPackFile
	}
	publicID, err := randomPublicID()
	if err != nil {
		return nil, "", err
	}
	var id int64
	oldFile := ""
	err = s.tx(ctx, func(tx *sql.Tx) error {
		proj, err := liveProject(ctx, tx, projectID)
		if err != nil {
			return err
		}
		if proj.Painted == 0 {
			return ErrNothingPainted
		}
		var old *Pack
		if proj.PackID != 0 {
			old, err = scanPack(tx.QueryRowContext(ctx, "SELECT "+packCols+" FROM packs WHERE id = ?", proj.PackID))
			if err != nil {
				return err
			}
		}
		var live, same int
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(status IN ('pending','approved')), 0),
			coalesce(sum(status IN ('pending','approved') AND sha256 = ?), 0) FROM packs`, in.SHA256).Scan(&live, &same); err != nil {
			return err
		}
		switch {
		case same > 0:
			return ErrPackExists
		case live >= MaxPacks && (old == nil || old.Status != PackApproved):
			return ErrPackLibraryFull
		}
		now := s.nowMillis()
		var by any
		if actor.ID != 0 {
			by = actor.ID
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO packs (name, description, format, min_format, max_format, source, sha1, sha256, size, files,
			  status, created_by, created_name, decided_name, created_at, decided_at, public_id) VALUES (?, ?, ?, ?, ?, 'creator', ?, ?, ?, ?, 'approved', ?, ?, ?, ?, ?, ?)`,
			in.Name, in.Description, in.Format, in.MinFormat, in.MaxFormat, in.SHA1, in.SHA256, in.Size, in.Files, by, actor.Name, "the pack creator", now, now, publicID)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		detail := itoa(int64(in.Files)) + " files, " + itoa(in.Size) + " bytes, sha1 " + in.SHA1
		if old != nil && old.Status == PackApproved {
			if _, err := tx.ExecContext(ctx, "UPDATE server_packs SET pack_id = ? WHERE pack_id = ?", id, old.ID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE packs SET status = 'retired', decided_name = ?, decided_at = ? WHERE id = ?", actor.Name, now, old.ID); err != nil {
				return err
			}
			oldFile = old.SHA256
			detail += "; takes the place of #" + itoa(old.ID)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pack_projects SET pack_id = ?, updated_at = ? WHERE id = ?", id, now, projectID); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "creator.build", "#"+itoa(id)+" "+in.Name, detail)
	})
	if err != nil {
		return nil, "", err
	}
	p, err := s.PackByID(ctx, id)
	return p, oldFile, err
}
