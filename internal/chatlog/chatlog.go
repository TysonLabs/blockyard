// Package chatlog reads what players said and did out of a Minecraft
// server's console log.
//
// The formats here were captured from real servers (Paper, Vanilla and
// Fabric 1.21.4); the captures are in testdata. A line that matches none
// of them yields no event: the parser never guesses.
//
// A player cannot forge an event of another player. Chat is one line, the
// server writes the speaker's name before the text, and every pattern is
// anchored at the start of the line.
package chatlog

import (
	"regexp"
	"strings"
)

// Kind says what an event is.
type Kind string

const (
	// Chat is a public message.
	Chat Kind = "chat"
	// Private is a message to one player or to a team (/msg, /tell, /w,
	// /teammsg, /tm). Only servers that log player commands show these.
	Private Kind = "private"
	// Action is a /me line.
	Action Kind = "action"
	// Command is any other command a player ran.
	Command Kind = "command"
	// Join and Leave are a player entering and leaving.
	Join  Kind = "join"
	Leave Kind = "leave"
	// Refused is a player who was not let in.
	Refused Kind = "refused"
	// Console is a message sent from the server console.
	Console Kind = "console"
)

// Kinds lists every kind, in the order a filter shows them.
var Kinds = []Kind{Chat, Private, Action, Command, Join, Leave, Refused, Console}

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool {
	for _, x := range Kinds {
		if k == x {
			return true
		}
	}
	return false
}

// Label is the kind's name for a page.
func (k Kind) Label() string {
	switch k {
	case Chat:
		return "Chat"
	case Private:
		return "Private message"
	case Action:
		return "Action"
	case Command:
		return "Command"
	case Join:
		return "Joined"
	case Leave:
		return "Left"
	case Refused:
		return "Not let in"
	case Console:
		return "Console"
	}
	return string(k)
}

// Event is one thing a player said or did.
type Event struct {
	Kind   Kind
	Player string // who; empty for Console
	Target string // for Private: the player or "team" it went to
	Body   string // the text
}

const (
	maxBody = 1000
	// A Java Edition name is 3 to 16 of these. The dot and the longer
	// limit leave room for the prefix that Bedrock players get.
	name = `[A-Za-z0-9_.*]{1,32}`
)

var (
	// "[21:07:08 INFO]: " (Paper) or "[21:08:22] [Server thread/INFO]: ".
	prefixRE = regexp.MustCompile(`^\[\d\d:\d\d:\d\d(?: INFO\]|\] \[[^\]/]{1,60}/INFO\]): `)

	chatRE    = regexp.MustCompile(`^<(` + name + `)> (.*)$`)
	actionRE  = regexp.MustCompile(`^\* (` + name + `) (.*)$`)
	commandRE = regexp.MustCompile(`^(` + name + `) issued server command: /(\S+) ?(.*)$`)
	joinRE    = regexp.MustCompile(`^(` + name + `) joined the game$`)
	leaveRE   = regexp.MustCompile(`^(` + name + `) left the game$`)
	refusedRE = regexp.MustCompile(`^Disconnecting (` + name + `) \(/[^)]*\): (.*)$`)
	consoleRE = regexp.MustCompile(`^\[(?:Rcon|Server)\] (.*)$`)
)

// privateCommands are the commands that carry a message to a player.
var privateCommands = map[string]bool{"msg": true, "tell": true, "w": true, "whisper": true}

// teamCommands carry a message to the player's team.
var teamCommands = map[string]bool{"teammsg": true, "tm": true}

// Parse reads one console line. ok is false when the line is not something
// a player said or did.
func Parse(line string) (ev Event, ok bool) {
	loc := prefixRE.FindStringIndex(line)
	if loc == nil {
		return Event{}, false
	}
	rest := line[loc[1]:]
	// The server marks chat that is not signed by the player's account.
	rest = strings.TrimPrefix(rest, "[Not Secure] ")
	switch {
	case chatRE.MatchString(rest):
		m := chatRE.FindStringSubmatch(rest)
		ev = Event{Kind: Chat, Player: m[1], Body: m[2]}
	case actionRE.MatchString(rest):
		m := actionRE.FindStringSubmatch(rest)
		ev = Event{Kind: Action, Player: m[1], Body: m[2]}
	case commandRE.MatchString(rest):
		m := commandRE.FindStringSubmatch(rest)
		// "minecraft:msg" is the same command as "msg".
		cmd := strings.ToLower(m[2])
		if i := strings.LastIndexByte(cmd, ':'); i >= 0 {
			cmd = cmd[i+1:]
		}
		switch {
		case privateCommands[cmd]:
			target, text, _ := strings.Cut(m[3], " ")
			ev = Event{Kind: Private, Player: m[1], Target: target, Body: text}
		case teamCommands[cmd]:
			ev = Event{Kind: Private, Player: m[1], Target: "team", Body: m[3]}
		case cmd == "me":
			// The server also writes the "* name text" line for this.
			return Event{}, false
		default:
			ev = Event{Kind: Command, Player: m[1], Body: "/" + strings.TrimSpace(m[2]+" "+m[3])}
		}
	case joinRE.MatchString(rest):
		ev = Event{Kind: Join, Player: joinRE.FindStringSubmatch(rest)[1]}
	case leaveRE.MatchString(rest):
		ev = Event{Kind: Leave, Player: leaveRE.FindStringSubmatch(rest)[1]}
	case refusedRE.MatchString(rest):
		// The network address in the line is left out on purpose.
		m := refusedRE.FindStringSubmatch(rest)
		ev = Event{Kind: Refused, Player: m[1], Body: m[2]}
	case consoleRE.MatchString(rest):
		ev = Event{Kind: Console, Body: consoleRE.FindStringSubmatch(rest)[1]}
	default:
		return Event{}, false
	}
	if len(ev.Target) > 64 {
		ev.Target = ev.Target[:64]
	}
	ev.Body = cut(ev.Body, maxBody)
	return ev, true
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
