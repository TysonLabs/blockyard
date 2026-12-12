package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Role is an account's role.
type Role string

const (
	// RoleParent owns the installation: accounts, limits, the audit log and
	// the chat archive.
	RoleParent Role = "parent"
	// RoleManager runs Minecraft servers inside the limits a parent sets.
	RoleManager Role = "manager"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleParent || r == RoleManager }

// Label is the role's name on a page.
func (r Role) Label() string {
	switch r {
	case RoleParent:
		return "Parent"
	case RoleManager:
		return "Server manager"
	}
	return "Unknown"
}

// User is one account. PasswordHash never leaves the server.
type User struct {
	ID           int64
	Username     string
	DisplayName  string
	Role         Role
	PasswordHash string
	Disabled     bool
	CreatedAt    int64
	UpdatedAt    int64
}

// Refusals a caller can show to the person as they are.
var (
	ErrNotFound       = errors.New("not found")
	ErrUsernameTaken  = errors.New("that username is already in use")
	ErrBadUsername    = errors.New("a username is 3 to 32 characters: lowercase letters, digits, - and _")
	ErrBadDisplayName = errors.New("a name is 1 to 60 characters, with no control characters")
	ErrBadRole        = errors.New("unknown role")
	ErrLastParent     = errors.New("this is the last active parent account")
	ErrSelf           = errors.New("you cannot do this to your own account")
	ErrSetupDone      = errors.New("setup is already complete")
)

var usernameRE = regexp.MustCompile(`^[a-z0-9_-]{3,32}$`)

// NormalizeUsername lowercases and trims a typed username and checks its
// grammar. Every write and every lookup goes through it.
func NormalizeUsername(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !usernameRE.MatchString(s) {
		return "", ErrBadUsername
	}
	return s, nil
}

// NormalizeDisplayName trims a display name and checks it.
func NormalizeDisplayName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > 60 {
		return "", ErrBadDisplayName
	}
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return "", ErrBadDisplayName
		}
	}
	return s, nil
}

// Actor is who performed an audited action. The zero Actor is "nobody signed
// in"; give it a Name such as "setup" or "host command".
type Actor struct {
	ID   int64 // 0 = no account
	Name string
}

// ActorOf is the Actor for a signed-in user.
func ActorOf(u *User) Actor { return Actor{ID: u.ID, Name: u.Username} }

const userCols = "id, username, display_name, role, password_hash, disabled, created_at, updated_at"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var role string
	var disabled int
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &role, &u.PasswordHash, &disabled, &u.CreatedAt, &u.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Role = Role(role)
	u.Disabled = disabled == 1
	return &u, nil
}

// NewUser is the input of CreateUser. PasswordHash is an encoded hash from
// the auth package, never a password.
type NewUser struct {
	Username     string
	DisplayName  string
	Role         Role
	PasswordHash string
}

func (n *NewUser) normalize() error {
	var err error
	if n.Username, err = NormalizeUsername(n.Username); err != nil {
		return err
	}
	if n.DisplayName, err = NormalizeDisplayName(n.DisplayName); err != nil {
		return err
	}
	if !n.Role.Valid() {
		return ErrBadRole
	}
	if n.PasswordHash == "" {
		return errors.New("empty password hash")
	}
	return nil
}

func insertUser(ctx context.Context, tx *sql.Tx, n NewUser, now int64) (int64, error) {
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE username = ?", n.Username).Scan(&exists); err != nil {
		return 0, err
	}
	if exists > 0 {
		return 0, ErrUsernameTaken
	}
	res, err := tx.ExecContext(ctx,
		"INSERT INTO users (username, display_name, role, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
		n.Username, n.DisplayName, string(n.Role), n.PasswordHash, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// CreateUser adds an account.
func (s *Store) CreateUser(ctx context.Context, actor Actor, n NewUser) (*User, error) {
	if err := n.normalize(); err != nil {
		return nil, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.nowMillis()
		var err error
		if id, err = insertUser(ctx, tx, n, now); err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "user.create", n.Username, "role="+string(n.Role))
	})
	if err != nil {
		return nil, err
	}
	return s.UserByID(ctx, id)
}

// CreateFirstParent adds the first account, a parent, and refuses when any
// account exists. The count and the insert share one write transaction, so
// two setup requests cannot both succeed.
func (s *Store) CreateFirstParent(ctx context.Context, n NewUser) (*User, error) {
	n.Role = RoleParent
	if err := n.normalize(); err != nil {
		return nil, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrSetupDone
		}
		now := s.nowMillis()
		var err error
		if id, err = insertUser(ctx, tx, n, now); err != nil {
			return err
		}
		return audit(ctx, tx, now, Actor{Name: "setup"}, "setup.complete", n.Username, "role=parent")
	})
	if err != nil {
		return nil, err
	}
	return s.UserByID(ctx, id)
}

// CountUsers is the number of accounts, disabled ones included.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n, err
}

// UserByID returns one account or ErrNotFound.
func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id = ?", id))
}

// UserByUsername returns one account or ErrNotFound. A username that fails
// the grammar is not found.
func (s *Store) UserByUsername(ctx context.Context, username string) (*User, error) {
	name, err := NormalizeUsername(username)
	if err != nil {
		return nil, ErrNotFound
	}
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE username = ?", name))
}

// ListUsers returns every account, parents first, then by username.
func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+" FROM users ORDER BY role = 'parent' DESC, username")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetPassword stores a new password hash and ends the account's sessions,
// except the one whose token hash is keepSession (nil ends them all). When a
// session is kept, the change is refused if that session has already ended.
func (s *Store) SetPassword(ctx context.Context, actor Actor, userID int64, hash string, keepSession []byte) error {
	if hash == "" {
		return errors.New("empty password hash")
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		u, err := scanUser(tx.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id = ?", userID))
		if err != nil {
			return err
		}
		if keepSession != nil {
			var exists int
			if err := tx.QueryRowContext(ctx,
				"SELECT count(*) FROM sessions WHERE user_id = ? AND token_hash = ?", userID, keepSession).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return ErrNotFound
			}
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?", hash, now, userID); err != nil {
			return err
		}
		if keepSession == nil {
			_, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?", userID, keepSession)
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, now, actor, "user.password", u.Username, "")
	})
}

// SetDisabled disables or enables an account. Disabling ends its sessions.
// It refuses to disable the actor's own account or the last active parent.
func (s *Store) SetDisabled(ctx context.Context, actor Actor, userID int64, disabled bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		u, err := scanUser(tx.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id = ?", userID))
		if err != nil {
			return err
		}
		if u.Disabled == disabled {
			return nil
		}
		if disabled {
			if actor.ID == userID {
				return ErrSelf
			}
			if u.Role == RoleParent {
				var others int
				if err := tx.QueryRowContext(ctx,
					"SELECT count(*) FROM users WHERE role = 'parent' AND disabled = 0 AND id <> ?", userID).Scan(&others); err != nil {
					return err
				}
				if others == 0 {
					return ErrLastParent
				}
			}
		}
		now := s.nowMillis()
		flag, action := 0, "user.enable"
		if disabled {
			flag, action = 1, "user.disable"
		}
		if _, err := tx.ExecContext(ctx, "UPDATE users SET disabled = ?, updated_at = ? WHERE id = ?", flag, now, userID); err != nil {
			return err
		}
		if disabled {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID); err != nil {
				return err
			}
		}
		return audit(ctx, tx, now, actor, action, u.Username, "")
	})
}
