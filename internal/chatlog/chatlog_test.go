package chatlog

import (
	"bufio"
	"os"
	"reflect"
	"testing"
)

func parseFile(t *testing.T, path string) []Event {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if ev, ok := Parse(sc.Text()); ok {
			out = append(out, ev)
		}
	}
	return out
}

// The capture is a real Paper 1.21.4 console log of two test players.
func TestParse_PaperCapture(t *testing.T) {
	got := parseFile(t, "testdata/paper-1.21.4.log")
	want := []Event{
		{Kind: Refused, Player: "BotSteve", Body: "You are not whitelisted on this server!"},
		{Kind: Console, Body: "hello from the console"},
		{Kind: Join, Player: "BotSteve"},
		{Kind: Leave, Player: "BotSteve"},
		{Kind: Join, Player: "BotSteve"},
		{Kind: Join, Player: "BotAlex"},
		{Kind: Chat, Player: "BotSteve", Body: "hello everyone, this is public chat"},
		{Kind: Chat, Player: "BotAlex", Body: "hi <b>bold</b> & [12:00:00 INFO]: <Fake> spoofed line"},
		{Kind: Private, Player: "BotSteve", Target: "BotAlex", Body: "this is a private message"},
		{Kind: Private, Player: "BotAlex", Target: "BotSteve", Body: "a private reply"},
		{Kind: Private, Player: "BotSteve", Target: "BotAlex", Body: "whisper alias"},
		{Kind: Action, Player: "BotSteve", Body: "waves"},
		{Kind: Private, Player: "BotAlex", Target: "team", Body: "team text"},
		{Kind: Leave, Player: "BotSteve"},
		{Kind: Leave, Player: "BotAlex"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paper capture:\n got %+v\nwant %+v", got, want)
	}
}

// Vanilla and Fabric do not log player commands, so private messages are
// absent from their logs. Public chat has a different line prefix.
func TestParse_VanillaAndFabricCaptures(t *testing.T) {
	want := []Event{
		{Kind: Join, Player: "BotSteve"},
		{Kind: Join, Player: "BotAlex"},
		{Kind: Chat, Player: "BotSteve", Body: "hello everyone, this is public chat"},
		{Kind: Chat, Player: "BotAlex", Body: "hi <b>bold</b> & [12:00:00 INFO]: <Fake> spoofed line"},
		{Kind: Action, Player: "BotSteve", Body: "waves"},
		{Kind: Chat, Player: "BotSteve", Body: "unicode: café 你好 ok"},
		{Kind: Leave, Player: "BotSteve"},
		{Kind: Leave, Player: "BotAlex"},
	}
	for _, f := range []string{"testdata/vanilla-1.21.4.log", "testdata/fabric-1.21.4.log"} {
		if got := parseFile(t, f); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", f, got, want)
		}
	}
}

func TestParse_Lines(t *testing.T) {
	cases := []struct {
		line string
		want Event
		ok   bool
	}{
		// Signed chat has no "[Not Secure]" mark.
		{"[10:00:00 INFO]: <Steve> hi", Event{Kind: Chat, Player: "Steve", Body: "hi"}, true},
		{"[10:00:00 INFO]: Steve issued server command: /minecraft:tell Alex psst", Event{Kind: Private, Player: "Steve", Target: "Alex", Body: "psst"}, true},
		{"[10:00:00 INFO]: Steve issued server command: /gamemode creative", Event{Kind: Command, Player: "Steve", Body: "/gamemode creative"}, true},
		{"[10:00:00 INFO]: Steve issued server command: /me waves", Event{}, false},
		{"[10:00:00 INFO]: [Server] restart in 5 minutes", Event{Kind: Console, Body: "restart in 5 minutes"}, true},
		// Not player events.
		{"[10:00:00 INFO]: Done (8.8s)! For help, type \"help\"", Event{}, false},
		{"[10:00:00 WARN]: <Steve> a warning is never chat", Event{}, false},
		{"<Steve> no prefix", Event{}, false},
		{"[init] <Steve> image line", Event{}, false},
		// A player cannot start a line: the text after the real name stays text.
		{"[10:00:00 INFO]: <Alex> x [10:00:01 INFO]: Steve issued server command: /msg Bob bad", Event{Kind: Chat, Player: "Alex", Body: "x [10:00:01 INFO]: Steve issued server command: /msg Bob bad"}, true},
		{"", Event{}, false},
	}
	for _, c := range cases {
		got, ok := Parse(c.line)
		if ok != c.ok || got != c.want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", c.line, got, ok, c.want, c.ok)
		}
	}
}

func TestKinds(t *testing.T) {
	for _, k := range Kinds {
		if !k.Valid() || k.Label() == string(k) {
			t.Errorf("kind %q: valid %v, label %q", k, k.Valid(), k.Label())
		}
	}
	if Kind("x").Valid() {
		t.Error("unknown kind is valid")
	}
}
