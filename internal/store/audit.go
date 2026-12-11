package store

import (
	"context"
	"database/sql"
	"errors"
)

// AuditEntry is one row of the audit log.
type AuditEntry struct {
	ID        int64
	At        int64 // unix milliseconds
	ActorID   int64 // 0 = no account
	ActorName string
	Action    string
	Target    string
	Detail    string
}

// audit appends a row inside the caller's transaction. Action is a fixed
// "<thing>.<verb>" code; target and detail are short server-built strings,
// never free text typed by a person.
func audit(ctx context.Context, tx *sql.Tx, at int64, actor Actor, action, target, detail string) error {
	if action == "" || actor.Name == "" {
		return errors.New("audit row needs an action and an actor name")
	}
	var actorID any
	if actor.ID != 0 {
		actorID = actor.ID
	}
	_, err := tx.ExecContext(ctx,
		"INSERT INTO audit_log (at, actor_id, actor_name, action, target, detail) VALUES (?, ?, ?, ?, ?, ?)",
		at, actorID, actor.Name, action, target, detail)
	return err
}

// Audit appends a row for an event that changes nothing else in the
// database, such as a refused sign-in.
func (s *Store) Audit(ctx context.Context, actor Actor, action, target, detail string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		return audit(ctx, tx, s.nowMillis(), actor, action, target, detail)
	})
}

// AuditPageMax is the largest page ListAudit returns.
const AuditPageMax = 200

// ListAudit returns up to limit rows, newest first, with ids below beforeID
// (0 = from the newest). more reports whether older rows exist.
func (s *Store) ListAudit(ctx context.Context, beforeID int64, limit int) (rows []AuditEntry, more bool, err error) {
	if limit <= 0 || limit > AuditPageMax {
		limit = AuditPageMax
	}
	q := "SELECT id, at, coalesce(actor_id, 0), actor_name, action, target, detail FROM audit_log"
	args := []any{}
	if beforeID > 0 {
		q += " WHERE id < ?"
		args = append(args, beforeID)
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit+1)
	res, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer res.Close()
	for res.Next() {
		var e AuditEntry
		if err := res.Scan(&e.ID, &e.At, &e.ActorID, &e.ActorName, &e.Action, &e.Target, &e.Detail); err != nil {
			return nil, false, err
		}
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
