package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Game settings are the lines of a Minecraft server's server.properties
// file. A server manager may set any of them, with three exceptions:
//
//   - locked keys carry the parent's controls (who can join, who wrote a
//     chat line, which network doors are open). Nobody edits them here.
//   - managed keys have their own field on the server's edit page.
//   - gated keys need a parent's switch in the settings.
//
// A value reaches the server image as one "key=value" line. The image
// applies the lines in order and the last one wins, so PropertyLines puts
// the locked keys last. That is the second guard; validation is the first.

// PropKind is the type of a known setting's value.
type PropKind int

const (
	PropBool PropKind = iota
	PropInt
	PropEnum
	PropText
)

// Gates are the parent switches a gated setting needs.
const (
	GateCommandBlocks = "command_blocks"
	GateResourcePacks = "resource_packs"
)

// Prop describes one known setting.
type Prop struct {
	Key     string
	Label   string
	Help    string
	Group   string
	Kind    PropKind
	Default string
	Min     int
	Max     int
	Options []string       // PropEnum
	Pattern *regexp.Regexp // PropText
	Gate    string         // "" or a Gate constant
}

// Groups, in page order.
const (
	GroupPlay    = "Play"
	GroupWorld   = "New world"
	GroupSpeed   = "Performance"
	GroupList    = "Server list"
	GroupOther   = "Other"
	GroupParents = "Needs a parent's switch"
)

// PropGroups is the page order of the groups.
var PropGroups = []string{GroupPlay, GroupWorld, GroupSpeed, GroupList, GroupOther, GroupParents}

var (
	seedRE = regexp.MustCompile(`^[A-Za-z0-9 _.-]{0,64}$`)
	urlRE  = regexp.MustCompile(`^(https://[A-Za-z0-9._~:/?#@!$&'()*+,;=%-]{1,290})?$`)
	sha1RE = regexp.MustCompile(`^([0-9a-fA-F]{40})?$`)
)

// PropCatalog is every known setting, in page order inside its group. Its
// defaults are Minecraft's own. Every key of it is sent at every start, so
// the page, and not an old file in the world folder, decides the value.
var PropCatalog = []Prop{
	{Key: "pvp", Label: "Players can hurt each other", Group: GroupPlay, Kind: PropBool, Default: "true"},
	{Key: "hardcore", Label: "Hardcore", Help: "A player who dies cannot play on. Hard to undo.", Group: GroupPlay, Kind: PropBool, Default: "false"},
	{Key: "force-gamemode", Label: "Force the game mode", Help: "Players go back to the server's game mode when they join.", Group: GroupPlay, Kind: PropBool, Default: "false"},
	{Key: "allow-flight", Label: "Allow flying", Help: "Do not kick players who fly in survival (needed by some mods).", Group: GroupPlay, Kind: PropBool, Default: "false"},
	{Key: "allow-nether", Label: "The Nether exists", Group: GroupPlay, Kind: PropBool, Default: "true"},
	{Key: "spawn-monsters", Label: "Monsters appear", Help: "Newer Minecraft versions use a game rule for this.", Group: GroupPlay, Kind: PropBool, Default: "true"},
	{Key: "spawn-protection", Label: "Spawn protection", Help: "Blocks around the spawn point that only operators can change. 0 turns it off.", Group: GroupPlay, Kind: PropInt, Default: "16", Min: 0, Max: 10000},
	{Key: "player-idle-timeout", Label: "Idle timeout", Help: "Minutes before an idle player is kicked. 0 never kicks.", Group: GroupPlay, Kind: PropInt, Default: "0", Min: 0, Max: 10080},

	{Key: "level-seed", Label: "World seed", Help: "Used only when the world is made. Letters, digits and spaces.", Group: GroupWorld, Kind: PropText, Default: "", Pattern: seedRE},
	{Key: "level-type", Label: "World type", Help: "Used only when the world is made.", Group: GroupWorld, Kind: PropEnum, Default: "minecraft:normal",
		Options: []string{"minecraft:normal", "minecraft:flat", "minecraft:large_biomes", "minecraft:amplified", "minecraft:single_biome_surface"}},
	{Key: "generate-structures", Label: "Villages and other structures", Help: "Used only when the world is made.", Group: GroupWorld, Kind: PropBool, Default: "true"},
	{Key: "max-world-size", Label: "World border limit", Help: "The farthest the world border can go, in blocks from the centre.", Group: GroupWorld, Kind: PropInt, Default: "29999984", Min: 1, Max: 29999984},

	{Key: "view-distance", Label: "View distance", Help: "Chunks sent to each player. Higher needs more memory.", Group: GroupSpeed, Kind: PropInt, Default: "10", Min: 2, Max: 32},
	{Key: "simulation-distance", Label: "Simulation distance", Help: "Chunks around each player where things move and grow.", Group: GroupSpeed, Kind: PropInt, Default: "10", Min: 2, Max: 32},
	{Key: "entity-broadcast-range-percentage", Label: "Entity range", Help: "How far away players see mobs and items, in percent.", Group: GroupSpeed, Kind: PropInt, Default: "100", Min: 10, Max: 1000},
	{Key: "max-tick-time", Label: "Watchdog time", Help: "Milliseconds one tick may take before the server stops itself. -1 turns it off.", Group: GroupSpeed, Kind: PropInt, Default: "60000", Min: -1, Max: 3600000},
	{Key: "network-compression-threshold", Label: "Compression threshold", Help: "Bytes. -1 turns compression off.", Group: GroupSpeed, Kind: PropInt, Default: "256", Min: -1, Max: 65535},
	{Key: "max-chained-neighbor-updates", Label: "Chained block updates", Help: "Limit of block updates in one chain. -1 means no limit.", Group: GroupSpeed, Kind: PropInt, Default: "1000000", Min: -1, Max: 100000000},
	{Key: "rate-limit", Label: "Packet limit", Help: "Packets a second before a player is kicked. 0 means no limit.", Group: GroupSpeed, Kind: PropInt, Default: "0", Min: 0, Max: 100000},
	{Key: "pause-when-empty-seconds", Label: "Pause when empty", Help: "Seconds without players before the world pauses. -1 never pauses.", Group: GroupSpeed, Kind: PropInt, Default: "60", Min: -1, Max: 86400},
	{Key: "sync-chunk-writes", Label: "Write chunks safely", Help: "Slower, but safer when the host loses power.", Group: GroupSpeed, Kind: PropBool, Default: "true"},
	{Key: "use-native-transport", Label: "Fast network code", Group: GroupSpeed, Kind: PropBool, Default: "true"},

	{Key: "enable-status", Label: "Show in the server list", Group: GroupList, Kind: PropBool, Default: "true"},
	{Key: "hide-online-players", Label: "Hide who is online", Group: GroupList, Kind: PropBool, Default: "false"},

	{Key: "broadcast-console-to-ops", Label: "Show console output to operators", Group: GroupOther, Kind: PropBool, Default: "true"},
	{Key: "log-ips", Label: "Write player addresses to the server log", Help: "Blockyard never stores them in the chat archive.", Group: GroupOther, Kind: PropBool, Default: "true"},
	{Key: "region-file-compression", Label: "World file compression", Group: GroupOther, Kind: PropEnum, Default: "deflate", Options: []string{"deflate", "lz4", "none"}},

	{Key: "enable-command-block", Label: "Command blocks", Help: "A command block can run any command, also one that prints a line that looks like chat.", Group: GroupParents, Kind: PropBool, Default: "false", Gate: GateCommandBlocks},
	{Key: "resource-pack", Label: "Resource pack address", Help: "A download link that every player's game is offered. It must start with https://", Group: GroupParents, Kind: PropText, Default: "", Pattern: urlRE, Gate: GateResourcePacks},
	{Key: "resource-pack-sha1", Label: "Resource pack SHA-1", Help: "40 hex characters, or empty.", Group: GroupParents, Kind: PropText, Default: "", Pattern: sha1RE, Gate: GateResourcePacks},
	{Key: "require-resource-pack", Label: "Players must accept the resource pack", Group: GroupParents, Kind: PropBool, Default: "false", Gate: GateResourcePacks},
}

var propByKey = func() map[string]*Prop {
	m := map[string]*Prop{}
	for i := range PropCatalog {
		m[PropCatalog[i].Key] = &PropCatalog[i]
	}
	return m
}()

// PropByKey returns the known setting with that key, or nil.
func PropByKey(key string) *Prop { return propByKey[key] }

// lockedProps are the keys that carry the parent's controls, with the
// value Blockyard sends at every start. An empty value means the server
// image owns the key and Blockyard sends nothing.
var lockedProps = map[string]string{
	"online-mode":               "true",  // a player is who the name says
	"white-list":                "true",  // only listed players join
	"enforce-whitelist":         "true",  // a removed player is kicked
	"enforce-secure-profile":    "true",  // chat is signed by its writer
	"accepts-transfers":         "false", // no player is sent here by another server
	"enable-query":              "false", // no second network door
	"enable-jmx-monitoring":     "false",
	"prevent-proxy-connections": "",
	"server-port":               "",
	"server-ip":                 "",
	"enable-rcon":               "",
	"broadcast-rcon-to-ops":     "",
	"op-permission-level":       "",
	"function-permission-level": "",
	"level-name":                "",
}

// lockedPrefixes close whole families of keys.
var lockedPrefixes = []string{"rcon.", "query.", "management-server-", "text-filtering-"}

// managedProps have their own field on the server's edit page.
var managedProps = map[string]bool{"motd": true, "difficulty": true, "gamemode": true, "max-players": true}

// Limits of the extra lines.
const (
	MaxExtraProps    = 60
	maxExtraValueLen = 300
)

// Refusals of a game setting. Their text is shown to the person, after
// the key they are about.
var (
	ErrPropLocked    = errors.New("this setting belongs to the parent controls and cannot be changed here")
	ErrPropManaged   = errors.New("this setting has its own field on the server's Change page")
	ErrPropGated     = errors.New("a parent must allow this in Settings first")
	ErrPropValue     = errors.New("that value is not allowed for this setting")
	ErrPropRange     = errors.New("that number is outside the allowed range")
	ErrPropHasField  = errors.New("this setting has its own field above; change it there")
	ErrPropLine      = errors.New("each extra line must look like key=value, with a key of small letters, digits, dots and dashes")
	ErrPropTwice     = errors.New("this setting is in the extra lines twice")
	ErrTooManyProps  = errors.New("there are too many extra lines")
	ErrPropLineValue = errors.New("the value must be plain text of at most 300 characters")
)

// PropError is a refusal about one setting.
type PropError struct {
	Key string // "" when the line had no usable key
	Err error  // one of the ErrProp sentinels
}

func (e *PropError) Error() string { return fmt.Sprintf("setting %q: %v", e.Key, e.Err) }
func (e *PropError) Unwrap() error { return e.Err }

var extraKeyRE = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)

// propLocked reports whether key carries a parent control.
func propLocked(key string) bool {
	if _, ok := lockedProps[key]; ok {
		return true
	}
	for _, p := range lockedPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// gateOpen reports whether the parent allows the gate.
func gateOpen(gate string, set Settings) bool {
	switch gate {
	case "":
		return true
	case GateCommandBlocks:
		return set.AllowCommandBlocks
	case GateResourcePacks:
		return set.AllowResourcePacks
	}
	return false
}

// GateOpen reports whether the parent's settings allow a gated setting.
func GateOpen(gate string, set Settings) bool { return gateOpen(gate, set) }

// check validates a value for a known setting and returns its stored form.
func (p *Prop) check(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch p.Kind {
	case PropBool:
		if v != "true" && v != "false" {
			return "", ErrPropValue
		}
	case PropInt:
		n, err := strconv.Atoi(v)
		if err != nil || strconv.Itoa(n) != v {
			return "", ErrPropValue
		}
		if n < p.Min || n > p.Max {
			return "", ErrPropRange
		}
	case PropEnum:
		ok := false
		for _, o := range p.Options {
			ok = ok || o == v
		}
		if !ok {
			return "", ErrPropValue
		}
	case PropText:
		if p.Pattern == nil || !p.Pattern.MatchString(v) {
			return "", ErrPropValue
		}
	}
	return v, nil
}

// ParseExtraProps reads the extra lines box: one key=value a line. Empty
// lines and lines that start with # are skipped.
func ParseExtraProps(text string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || !extraKeyRE.MatchString(key) {
			return nil, &PropError{Err: ErrPropLine}
		}
		if _, twice := out[key]; twice {
			return nil, &PropError{Key: key, Err: ErrPropTwice}
		}
		if len(out) >= MaxExtraProps {
			return nil, &PropError{Err: ErrTooManyProps}
		}
		out[key] = value
	}
	return out, nil
}

// checkExtra validates one extra line against the closed keys.
func checkExtra(key, value string, set Settings) error {
	switch {
	case !extraKeyRE.MatchString(key):
		return &PropError{Err: ErrPropLine}
	case propLocked(key):
		return &PropError{Key: key, Err: ErrPropLocked}
	case managedProps[key]:
		return &PropError{Key: key, Err: ErrPropManaged}
	case propByKey[key] != nil:
		return &PropError{Key: key, Err: ErrPropHasField}
	case strings.HasPrefix(key, "resource-pack") && !set.AllowResourcePacks:
		return &PropError{Key: key, Err: ErrPropGated}
	}
	if len(value) > maxExtraValueLen {
		return &PropError{Key: key, Err: ErrPropLineValue}
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return &PropError{Key: key, Err: ErrPropLineValue}
		}
	}
	return nil
}

// ServerProps is what a server's game settings are: the known settings
// that differ from their default, and the extra lines.
type ServerProps struct {
	Known map[string]string
	Extra map[string]string
}

// Value returns the value of a known setting, or its default.
func (sp ServerProps) Value(p *Prop) string {
	if v, ok := sp.Known[p.Key]; ok {
		return v
	}
	return p.Default
}

// ExtraText is the extra lines as the page's box shows them.
func (sp ServerProps) ExtraText() string {
	keys := make([]string, 0, len(sp.Extra))
	for k := range sp.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + sp.Extra[k] + "\n")
	}
	return b.String()
}

func readProps(ctx context.Context, q querier, serverID int64) (ServerProps, error) {
	sp := ServerProps{Known: map[string]string{}, Extra: map[string]string{}}
	rows, err := q.QueryContext(ctx, "SELECT key, value FROM server_properties WHERE server_id = ?", serverID)
	if err != nil {
		return sp, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return sp, err
		}
		if propByKey[k] != nil {
			sp.Known[k] = v
		} else {
			sp.Extra[k] = v
		}
	}
	return sp, rows.Err()
}

// ServerProperties returns a server's game settings.
func (s *Store) ServerProperties(ctx context.Context, serverID int64) (ServerProps, error) {
	return readProps(ctx, s.db, serverID)
}

// SaveServerProperties replaces a server's game settings. known holds a
// value for known settings (a missing key means "leave as it is"); extra
// is the whole set of extra lines. The change applies at the next start.
//
// A gated setting whose gate is closed is refused when its value changes,
// and kept as it is otherwise: a closed gate must not make the whole form
// unusable.
func (s *Store) SaveServerProperties(ctx context.Context, actor Actor, serverID int64, known, extra map[string]string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		sv, err := liveServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		set, err := readSettings(ctx, tx)
		if err != nil {
			return err
		}
		old, err := readProps(ctx, tx, serverID)
		if err != nil {
			return err
		}
		next := ServerProps{Known: map[string]string{}, Extra: map[string]string{}}
		for i := range PropCatalog {
			p := &PropCatalog[i]
			cur := old.Value(p)
			v, given := known[p.Key]
			if !given {
				v = cur
			}
			v, err := p.check(v)
			if err != nil {
				return &PropError{Key: p.Key, Err: err}
			}
			if v != cur && !gateOpen(p.Gate, set) {
				return &PropError{Key: p.Key, Err: ErrPropGated}
			}
			if v != p.Default {
				next.Known[p.Key] = v
			}
		}
		if len(extra) > MaxExtraProps {
			return &PropError{Err: ErrTooManyProps}
		}
		for k, v := range extra {
			// An extra line that is already stored and unchanged stays,
			// except when it is closed now for every case (locked keys).
			if cur, had := old.Extra[k]; had && cur == v && !propLocked(k) && !managedProps[k] && propByKey[k] == nil {
				next.Extra[k] = v
				continue
			}
			if err := checkExtra(k, v, set); err != nil {
				return err
			}
			next.Extra[k] = v
		}

		changes := propChanges(old, next)
		if len(changes) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM server_properties WHERE server_id = ?", serverID); err != nil {
			return err
		}
		for _, m := range []map[string]string{next.Known, next.Extra} {
			for k, v := range m {
				if _, err := tx.ExecContext(ctx, "INSERT INTO server_properties (server_id, key, value) VALUES (?, ?, ?)", serverID, k, v); err != nil {
					return err
				}
			}
		}
		now := s.nowMillis()
		if _, err := tx.ExecContext(ctx, "UPDATE servers SET updated_at = ? WHERE id = ?", now, serverID); err != nil {
			return err
		}
		// Every change is in the audit log. A long list goes into more
		// than one row, so no row is too long to read and nothing is cut.
		for _, detail := range auditChunks(changes, 900) {
			if err := audit(ctx, tx, now, actor, "server.game_settings", auditTarget(sv.ID, sv.Name), detail); err != nil {
				return err
			}
		}
		return nil
	})
}

// auditChunks joins the changes with "; " into strings of about limit
// bytes. A change is never split or left out.
func auditChunks(changes []string, limit int) []string {
	var out []string
	cur := ""
	for _, c := range changes {
		if cur != "" && len(cur)+2+len(c) > limit {
			out = append(out, cur)
			cur = ""
		}
		if cur != "" {
			cur += "; "
		}
		cur += c
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// propChanges lists what differs, as "key: old -> new", sorted by key.
func propChanges(old, next ServerProps) []string {
	flat := func(sp ServerProps) map[string]string {
		m := map[string]string{}
		for i := range PropCatalog {
			m[PropCatalog[i].Key] = sp.Value(&PropCatalog[i])
		}
		for k, v := range sp.Extra {
			m[k] = v
		}
		return m
	}
	a, b := flat(old), flat(next)
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		av, aok := a[k]
		bv, bok := b[k]
		switch {
		case aok && !bok:
			out = append(out, fmt.Sprintf("%s: %q -> removed", k, av))
		case av != bv || !aok:
			out = append(out, fmt.Sprintf("%s: %q -> %q", k, av, bv))
		}
	}
	sort.Strings(out)
	return out
}

// PropertyLines is what a server gets at a start: one "key=value" a line.
// The server image applies them in order and the last line of a key wins,
// so the order is: extra lines, known settings, locked keys. A gated
// setting whose gate is closed is sent with its default.
//
// link, when not nil, is the server's library pack: it sets the three
// resource pack settings, whatever was typed for them.
//
// A stored line that is closed now (the catalogue or the locks grew since
// it was saved) is left out.
func PropertyLines(sp ServerProps, set Settings, link *PackLink) []string {
	var lines []string
	extra := make([]string, 0, len(sp.Extra))
	for k := range sp.Extra {
		extra = append(extra, k)
	}
	sort.Strings(extra)
	for _, k := range extra {
		if checkExtra(k, sp.Extra[k], set) == nil {
			lines = append(lines, k+"="+sp.Extra[k])
		}
	}
	for i := range PropCatalog {
		p := &PropCatalog[i]
		v := sp.Value(p)
		if checked, err := p.check(v); err != nil || !gateOpen(p.Gate, set) {
			v = p.Default
		} else {
			v = checked
		}
		// A library pack takes the place of a typed link. Blockyard built
		// this link itself, so it needs no parent's switch.
		if link != nil {
			switch p.Key {
			case "resource-pack":
				v = link.URL
			case "resource-pack-sha1":
				v = link.SHA1
			case "require-resource-pack":
				v = strconv.FormatBool(link.Required)
			}
		}
		lines = append(lines, p.Key+"="+v)
	}
	locked := make([]string, 0, len(lockedProps))
	for k, v := range lockedProps {
		if v != "" {
			locked = append(locked, k+"="+v)
		}
	}
	sort.Strings(locked)
	return append(lines, locked...)
}
