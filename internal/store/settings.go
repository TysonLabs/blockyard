package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Settings are the limits and choices a parent controls. Server managers
// work inside them and cannot change them.
type Settings struct {
	// EULAAccepted records that a parent accepted the Minecraft End User
	// License Agreement. No server starts without it.
	EULAAccepted bool
	// Image is the container image Java servers run.
	Image string
	// PublicHost is the name or address friends type to connect. It is
	// only shown on pages; empty hides it.
	PublicHost string
	// MaxServers caps how many servers may exist (deleted ones excluded).
	MaxServers int
	// MaxRunning caps how many servers may run at once.
	MaxRunning int
	// MaxMemoryMB caps the Java heap of one server.
	MaxMemoryMB int
	// PortFirst and PortCount are the range of TCP ports Java servers get.
	PortFirst int
	PortCount int
	// AllowPartialChat lets a server manager create server types whose
	// private messages are not known to reach the server log.
	AllowPartialChat bool
	// AllowCommandBlocks lets a server manager turn command blocks on. A
	// command block can print lines that look like chat.
	AllowCommandBlocks bool
	// AllowResourcePacks lets a server manager set a resource pack: a
	// download link that every player's game is offered.
	AllowResourcePacks bool
	// AllowJoinPages lets a server manager publish a join page for a
	// server on the public file listener.
	AllowJoinPages bool
	// FilesPort is the TCP port of the public file listener, which hands
	// library packs to players' games. 0 turns it off.
	FilesPort int
}

// DefaultSettings are the settings of a new install.
func DefaultSettings() Settings {
	return Settings{
		Image:       "itzg/minecraft-server:stable",
		MaxServers:  5,
		MaxRunning:  2,
		MaxMemoryMB: 4096,
		PortFirst:   25565,
		PortCount:   10,
	}
}

// Bounds of the settings a parent can type.
const (
	MinMemoryMB        = 1024
	MaxMemoryMBCeiling = 32768
	MaxServersCeiling  = 50
	MaxRunningCeiling  = 20
	MaxPortCount       = 100
)

var (
	ErrBadImage      = errors.New("the image name is not a valid container image reference")
	ErrBadPublicHost = errors.New("the address for friends must be a host name or an IP address, without a port")
	ErrBadLimit      = errors.New("a limit is outside its allowed range")
	ErrBadPortRange  = errors.New("the port range must stay between 1024 and 65535")
	ErrBadFilesPort  = errors.New("the file port must be 0 (off) or between 1024 and 65535, and outside the server port range")
)

var (
	imageRE = regexp.MustCompile(`^[a-z0-9]+(?:[._/-][a-z0-9]+)*(?::[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?$`)
	hostRE  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// Validate checks every field against its bounds.
func (s *Settings) Validate() error {
	s.Image = strings.TrimSpace(s.Image)
	s.PublicHost = strings.TrimSpace(s.PublicHost)
	if len(s.Image) > 200 || !imageRE.MatchString(s.Image) {
		return ErrBadImage
	}
	if s.PublicHost != "" && !hostRE.MatchString(s.PublicHost) {
		return ErrBadPublicHost
	}
	if s.MaxServers < 1 || s.MaxServers > MaxServersCeiling ||
		s.MaxRunning < 1 || s.MaxRunning > MaxRunningCeiling ||
		s.MaxMemoryMB < MinMemoryMB || s.MaxMemoryMB > MaxMemoryMBCeiling {
		return ErrBadLimit
	}
	if s.PortCount < 1 || s.PortCount > MaxPortCount {
		return ErrBadLimit
	}
	if s.PortFirst < 1024 || s.PortFirst+s.PortCount-1 > 65535 {
		return ErrBadPortRange
	}
	if s.FilesPort != 0 && (s.FilesPort < 1024 || s.FilesPort > 65535 ||
		(s.FilesPort >= s.PortFirst && s.FilesPort < s.PortFirst+s.PortCount)) {
		return ErrBadFilesPort
	}
	return nil
}

// encode returns the settings as key → stored text.
func (s Settings) encode() map[string]string {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return map[string]string{
		"eula_accepted":        b(s.EULAAccepted),
		"image":                s.Image,
		"public_host":          s.PublicHost,
		"max_servers":          strconv.Itoa(s.MaxServers),
		"max_running":          strconv.Itoa(s.MaxRunning),
		"max_memory_mb":        strconv.Itoa(s.MaxMemoryMB),
		"port_first":           strconv.Itoa(s.PortFirst),
		"port_count":           strconv.Itoa(s.PortCount),
		"files_port":           strconv.Itoa(s.FilesPort),
		"allow_partial_chat":   b(s.AllowPartialChat),
		"allow_command_blocks": b(s.AllowCommandBlocks),
		"allow_resource_packs": b(s.AllowResourcePacks),
		"allow_join_pages":     b(s.AllowJoinPages),
	}
}

// decode applies stored rows on top of the defaults. A stored value that
// does not parse is an error: a limit that cannot be read is not a default.
func decodeSettings(rows map[string]string) (Settings, error) {
	s := DefaultSettings()
	var err error
	num := func(key string, dst *int) {
		v, ok := rows[key]
		if !ok || err != nil {
			return
		}
		n, e := strconv.Atoi(v)
		if e != nil {
			err = fmt.Errorf("setting %s: %w", key, e)
			return
		}
		*dst = n
	}
	flag := func(key string, dst *bool) {
		v, ok := rows[key]
		if !ok || err != nil {
			return
		}
		switch v {
		case "1":
			*dst = true
		case "0":
			*dst = false
		default:
			err = fmt.Errorf("setting %s: not 0 or 1", key)
		}
	}
	flag("eula_accepted", &s.EULAAccepted)
	flag("allow_partial_chat", &s.AllowPartialChat)
	flag("allow_command_blocks", &s.AllowCommandBlocks)
	flag("allow_resource_packs", &s.AllowResourcePacks)
	flag("allow_join_pages", &s.AllowJoinPages)
	num("max_servers", &s.MaxServers)
	num("max_running", &s.MaxRunning)
	num("max_memory_mb", &s.MaxMemoryMB)
	num("port_first", &s.PortFirst)
	num("port_count", &s.PortCount)
	num("files_port", &s.FilesPort)
	if v, ok := rows["image"]; ok {
		s.Image = v
	}
	if v, ok := rows["public_host"]; ok {
		s.PublicHost = v
	}
	if err != nil {
		return Settings{}, err
	}
	if err := s.Validate(); err != nil {
		return Settings{}, fmt.Errorf("stored settings: %w", err)
	}
	return s, nil
}

// querier is the read side shared by *sql.DB and *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readSettingRows(ctx context.Context, q querier) (map[string]string, error) {
	res, err := q.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	rows := map[string]string{}
	for res.Next() {
		var k, v string
		if err := res.Scan(&k, &v); err != nil {
			return nil, err
		}
		rows[k] = v
	}
	return rows, res.Err()
}

func readSettings(ctx context.Context, q querier) (Settings, error) {
	rows, err := readSettingRows(ctx, q)
	if err != nil {
		return Settings{}, err
	}
	return decodeSettings(rows)
}

// Settings returns the current settings.
func (s *Store) Settings(ctx context.Context) (Settings, error) {
	return readSettings(ctx, s.db)
}

// SaveSettings stores new settings and records each changed value in the
// audit log. It returns the settings as stored.
func (s *Store) SaveSettings(ctx context.Context, actor Actor, next Settings) (Settings, error) {
	if err := next.Validate(); err != nil {
		return Settings{}, err
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		old, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		was, now := old.encode(), next.encode()
		var changed []string
		at := s.nowMillis()
		for k, v := range now {
			if was[k] == v {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
				 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, k, v, at); err != nil {
				return err
			}
			changed = append(changed, k+"="+was[k]+"→"+v)
		}
		if len(changed) == 0 {
			return nil
		}
		sort.Strings(changed)
		return audit(ctx, tx, at, actor, "settings.change", "settings", strings.Join(changed, ", "))
	})
	if err != nil {
		return Settings{}, err
	}
	return next, nil
}

// InstanceID is a short random name for this install, created on first use.
// Container and volume names carry it, so a new install on the same host
// never picks up an older install's worlds.
func (s *Store) InstanceID(ctx context.Context) (string, error) {
	var id string
	err := s.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = 'instance_id'").Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		b := make([]byte, 4)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		id = hex.EncodeToString(b)
		_, err = tx.ExecContext(ctx, "INSERT INTO settings (key, value, updated_at) VALUES ('instance_id', ?, ?)", id, s.nowMillis())
		return err
	})
	if err != nil {
		return "", err
	}
	if len(id) != 8 {
		return "", errors.New("stored instance id is malformed")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", errors.New("stored instance id is malformed")
	}
	return id, nil
}
