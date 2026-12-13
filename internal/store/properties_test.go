package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func propErr(t *testing.T, err error) (string, error) {
	t.Helper()
	var pe *PropError
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a PropError", err)
	}
	return pe.Key, pe.Err
}

func TestProps_ClosedKeysAreRefused(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, nil)
	kid := Actor{Name: "kiddo"}
	sv, err := s.CreateServer(ctx, kid, input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	// Every key that carries a parent control, and the families.
	locked := []string{"online-mode", "white-list", "enforce-whitelist", "enforce-secure-profile", "server-port", "server-ip",
		"enable-rcon", "rcon.password", "rcon.port", "broadcast-rcon-to-ops", "enable-query", "query.port", "op-permission-level",
		"function-permission-level", "level-name", "accepts-transfers", "prevent-proxy-connections", "enable-jmx-monitoring",
		"management-server-port", "management-server-secret", "text-filtering-config", "text-filtering-version"}
	for _, k := range locked {
		err := s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{k: "false"})
		if key, why := propErr(t, err); key != k || !errors.Is(why, ErrPropLocked) {
			t.Errorf("%s: %v, want ErrPropLocked", k, err)
		}
	}
	for _, k := range []string{"motd", "difficulty", "gamemode", "max-players"} {
		if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{k: "x"})); !errors.Is(why, ErrPropManaged) {
			t.Errorf("%s: %v, want ErrPropManaged", k, why)
		}
	}
	if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{"pvp": "false"})); !errors.Is(why, ErrPropHasField) {
		t.Errorf("a known key as an extra line: %v", why)
	}
	// Gated keys with the gates closed.
	if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"enable-command-block": "true"}, nil)); !errors.Is(why, ErrPropGated) {
		t.Errorf("command blocks with the gate closed: %v", why)
	}
	if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"resource-pack": "https://example.net/p.zip"}, nil)); !errors.Is(why, ErrPropGated) {
		t.Errorf("resource pack with the gate closed: %v", why)
	}
	if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{"resource-pack-prompt": "hi"})); !errors.Is(why, ErrPropGated) {
		t.Errorf("resource pack extra line with the gate closed: %v", why)
	}
	// Values.
	bad := map[string]string{"pvp": "yes", "view-distance": "64", "spawn-protection": "-1", "level-type": "minecraft:void",
		"level-seed": "a\nonline-mode=false", "region-file-compression": "zip", "max-tick-time": "1e3", "simulation-distance": "010"}
	for k, v := range bad {
		if key, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{k: v}, nil)); key != k || (!errors.Is(why, ErrPropValue) && !errors.Is(why, ErrPropRange)) {
			t.Errorf("%s=%q: %v", k, v, why)
		}
	}
	for _, v := range []string{"line\nbreak", "tab\there", "café", strings.Repeat("x", 301)} {
		if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{"some-key": v})); !errors.Is(why, ErrPropLineValue) {
			t.Errorf("extra value %q: %v", v, why)
		}
	}
	for _, k := range []string{"Online-Mode", "a b", "", "-x", "k=", strings.Repeat("k", 65)} {
		if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{k: "v"})); !errors.Is(why, ErrPropLine) {
			t.Errorf("extra key %q: %v", k, why)
		}
	}
	// Nothing of all that was stored or audited.
	if sp, err := s.ServerProperties(ctx, sv.ID); err != nil || len(sp.Known)+len(sp.Extra) != 0 {
		t.Fatalf("refused settings were stored: %+v, %v", sp, err)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 50)
	for _, r := range rows {
		if r.Action == "server.game_settings" {
			t.Fatalf("a refused change was audited: %+v", r)
		}
	}
}

func TestParseExtraProps(t *testing.T) {
	got, err := ParseExtraProps("# a comment\r\n\r\n some-key = hello world \nother.key=a=b\n")
	if err != nil || len(got) != 2 || got["some-key"] != "hello world" || got["other.key"] != "a=b" {
		t.Fatalf("parse = %v, %v", got, err)
	}
	for text, want := range map[string]error{
		"no equals sign":      ErrPropLine,
		"UPPER=1":             ErrPropLine,
		"a=1\na=2":            ErrPropTwice,
		"=x":                  ErrPropLine,
		"online-mode=false\r": nil, // parsing does not judge keys; saving does
	} {
		_, err := ParseExtraProps(text)
		if want == nil {
			if err != nil {
				t.Errorf("%q: %v", text, err)
			}
			continue
		}
		if !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", text, err, want)
		}
	}
	many := strings.Repeat("k=v\n", 0)
	for i := 0; i <= MaxExtraProps; i++ {
		many += "key-" + itoa(int64(i)) + "=v\n"
	}
	if _, err := ParseExtraProps(many); !errors.Is(err, ErrTooManyProps) {
		t.Errorf("%d lines: %v", MaxExtraProps+1, err)
	}
}

func TestProps_SaveAuditAndLines(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	set := acceptEULA(t, s, nil)
	kid := Actor{Name: "kiddo"}
	sv, err := s.CreateServer(ctx, kid, input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"pvp": "false", "view-distance": " 12 ", "hardcore": "false"},
		map[string]string{"bug-report-link": "https://example.net/x", "zz-new-key": "1"}); err != nil {
		t.Fatal(err)
	}
	sp, err := s.ServerProperties(ctx, sv.ID)
	if err != nil || sp.Known["pvp"] != "false" || sp.Known["view-distance"] != "12" || len(sp.Known) != 2 || len(sp.Extra) != 2 {
		t.Fatalf("stored = %+v, %v (a value equal to the default is not stored)", sp, err)
	}
	// A save without changes writes no audit row. A missing known key
	// keeps its value.
	if err := s.SaveServerProperties(ctx, kid, sv.ID, nil, sp.Extra); err != nil {
		t.Fatal(err)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 50)
	var details []string
	for _, r := range rows {
		if r.Action == "server.game_settings" {
			details = append(details, r.Detail)
		}
	}
	if len(details) != 1 || !strings.Contains(details[0], `pvp: "true" -> "false"`) || !strings.Contains(details[0], `view-distance: "10" -> "12"`) || !strings.Contains(details[0], "zz-new-key") {
		t.Fatalf("audit = %q", details)
	}

	lines := PropertyLines(sp, set, nil)
	at := func(prefix string) int {
		found := -1
		for i, l := range lines {
			if strings.HasPrefix(l, prefix) {
				if found >= 0 {
					t.Fatalf("%s is in the lines twice", prefix)
				}
				found = i
			}
		}
		return found
	}
	// Every known key is sent, the changed ones with their value.
	if lines[at("pvp=")] != "pvp=false" || lines[at("view-distance=")] != "view-distance=12" || lines[at("allow-flight=")] != "allow-flight=false" {
		t.Fatalf("lines = %v", lines)
	}
	if at("zz-new-key=") < 0 || at("zz-new-key=") > at("pvp=") {
		t.Fatal("extra lines must come before the known settings")
	}
	// The parent's keys come last, with their fixed values.
	for _, want := range []string{"online-mode=true", "white-list=true", "enforce-whitelist=true", "enforce-secure-profile=true", "accepts-transfers=false", "enable-query=false"} {
		i := at(strings.SplitN(want, "=", 2)[0] + "=")
		if i < 0 || lines[i] != want || i < len(PropCatalog) {
			t.Errorf("%s: at %d in %d lines", want, i, len(lines))
		}
	}
	for _, l := range lines {
		if strings.ContainsAny(l, "\r\n") {
			t.Fatalf("a line holds a line break: %q", l)
		}
	}
}

// A parent's switch opens a gated setting; closing it again sends the
// default, keeps the form usable, and does not lose the stored value.
func TestProps_GatesOpenAndClose(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	set := acceptEULA(t, s, func(st *Settings) { st.AllowCommandBlocks = true; st.AllowResourcePacks = true })
	kid := Actor{Name: "kiddo"}
	sv, _ := s.CreateServer(ctx, kid, input("Survival"))
	if err := s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"enable-command-block": "true", "resource-pack": "https://example.net/p.zip"},
		map[string]string{"resource-pack-prompt": "please"}); err != nil {
		t.Fatal(err)
	}
	sp, _ := s.ServerProperties(ctx, sv.ID)
	open := strings.Join(PropertyLines(sp, set, nil), "\n")
	if !strings.Contains(open, "enable-command-block=true") || !strings.Contains(open, "resource-pack=https://example.net/p.zip") || !strings.Contains(open, "resource-pack-prompt=please") {
		t.Fatalf("open gates: %s", open)
	}
	for _, bad := range []string{"http://example.net/p.zip", "https://example.net/p zip", "javascript:alert(1)"} {
		if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"resource-pack": bad}, nil)); !errors.Is(why, ErrPropValue) {
			t.Errorf("resource-pack=%q: %v", bad, why)
		}
	}
	closed := set
	closed.AllowCommandBlocks, closed.AllowResourcePacks = false, false
	if _, err := s.SaveSettings(ctx, Actor{Name: "dana"}, closed); err != nil {
		t.Fatal(err)
	}
	shut := strings.Join(PropertyLines(sp, closed, nil), "\n")
	if !strings.Contains(shut, "enable-command-block=false") || !strings.Contains(shut, "resource-pack=\n") || strings.Contains(shut, "resource-pack-prompt") {
		t.Fatalf("closed gates: %s", shut)
	}
	// The form still saves other things, and cannot change the gated ones.
	if err := s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"pvp": "false"}, sp.Extra); err != nil {
		t.Fatalf("save with closed gates: %v", err)
	}
	if _, why := propErr(t, s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"enable-command-block": "false"}, sp.Extra)); !errors.Is(why, ErrPropGated) {
		t.Errorf("changing a gated value with the gate closed: %v", why)
	}
}

// A save with many changes keeps every one of them in the audit log.
func TestProps_LongChangeListIsAuditedInFull(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, nil)
	kid := Actor{Name: "kiddo"}
	sv, _ := s.CreateServer(ctx, kid, input("Survival"))
	extra := map[string]string{}
	for i := 0; i < MaxExtraProps; i++ {
		extra["key-"+itoa(int64(i))] = strings.Repeat("v", 200)
	}
	if err := s.SaveServerProperties(ctx, kid, sv.ID, map[string]string{"pvp": "false"}, extra); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveServerProperties(ctx, kid, sv.ID, nil, map[string]string{"key-1": "kept"}); err != nil {
		t.Fatal(err)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 200)
	all, n := "", 0
	for _, r := range rows {
		if r.Action == "server.game_settings" {
			all += r.Detail + "\n"
			n++
			if len(r.Detail) > 1200 {
				t.Errorf("an audit row is %d bytes long", len(r.Detail))
			}
		}
	}
	if n < 3 || !strings.Contains(all, `pvp: "true" -> "false"`) || !strings.Contains(all, `key-59: "" -> "`+strings.Repeat("v", 200)+`"`) ||
		!strings.Contains(all, `key-0: "`+strings.Repeat("v", 200)+`" -> removed`) {
		t.Fatalf("%d audit rows do not hold every change", n)
	}
}
