package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestGameSettings_KidChangesEverythingButTheParentControls(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	if r := parent.postForm("/settings", settingsForm(nil)); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	if r := kid.postForm("/servers", serverFields("Survival", nil)); r.status != http.StatusSeeOther {
		t.Fatalf("create: %d", r.status)
	}
	sv, _ := e.store.ListServers(context.Background(), false)
	base := "/servers/" + itoa(sv[0].ID)

	page := kid.get(base + "/game")
	if page.status != http.StatusOK || !strings.Contains(page.body, `name="p.view-distance"`) || !strings.Contains(page.body, `value="10"`) {
		t.Fatalf("page: %d", page.status)
	}
	// The gated fields are there, closed.
	if !strings.Contains(page.body, "A parent has not allowed this.") {
		t.Fatal("the page does not say that command blocks need a parent")
	}
	// The parent's keys have no field.
	for _, k := range []string{"online-mode", "white-list", "enforce-secure-profile", "server-port"} {
		if strings.Contains(page.body, `name="p.`+k+`"`) {
			t.Errorf("the page has a field for %s", k)
		}
	}

	form := func(change func(url.Values)) url.Values {
		f := url.Values{"p.view-distance": {"12"}, "p.simulation-distance": {"8"}, "has.pvp": {"1"}, "has.hardcore": {"1"}, "p.hardcore": {"true"},
			"extra": {"zz-new-key=<b>hi</b>\n"}}
		if change != nil {
			change(f)
		}
		return f
	}
	// Attempts on the parent controls, by every way the form offers.
	attempts := map[string]func(url.Values){
		"extra line online-mode":   func(f url.Values) { f.Set("extra", "online-mode=false") },
		"extra line white-list":    func(f url.Values) { f.Set("extra", "x=1\nwhite-list=false") },
		"extra line rcon password": func(f url.Values) { f.Set("extra", "rcon.password=abc") },
		"a field named online-mode with an extra": func(f url.Values) {
			f.Set("p.online-mode", "false")
			f.Set("extra", "enforce-secure-profile=false")
		},
		"line break in a seed":    func(f url.Values) { f.Set("p.level-seed", "abc\nonline-mode=false") },
		"gated command blocks":    func(f url.Values) { f.Set("has.enable-command-block", "1"); f.Set("p.enable-command-block", "true") },
		"gated resource pack":     func(f url.Values) { f.Set("p.resource-pack", "https://example.net/p.zip") },
		"number out of range":     func(f url.Values) { f.Set("p.view-distance", "99") },
		"known key as an extra":   func(f url.Values) { f.Set("extra", "pvp=false") },
		"managed key as an extra": func(f url.Values) { f.Set("extra", "motd=hello") },
	}
	for name, change := range attempts {
		r := kid.postForm(base+"/game", form(change))
		if r.status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", name, r.status)
		}
	}
	if sp, _ := e.store.ServerProperties(context.Background(), sv[0].ID); len(sp.Known)+len(sp.Extra) != 0 {
		t.Fatalf("a refused form stored something: %+v", sp)
	}
	// A refused form keeps what was typed and names the key.
	r := kid.postForm(base+"/game", form(func(f url.Values) { f.Set("extra", "online-mode=false") }))
	if !strings.Contains(r.body, "online-mode: This setting belongs to the parent controls") || !strings.Contains(r.body, `value="12"`) || !strings.Contains(r.body, "online-mode=false") {
		t.Fatal("the refusal does not name the key or lost the typed values")
	}

	// A good form saves; pvp was unticked, so it is off.
	if r := kid.postForm(base+"/game", form(nil)); r.status != http.StatusSeeOther {
		t.Fatalf("save: %d %s", r.status, r.body)
	}
	sp, _ := e.store.ServerProperties(context.Background(), sv[0].ID)
	if sp.Known["view-distance"] != "12" || sp.Known["pvp"] != "false" || sp.Known["hardcore"] != "true" || sp.Extra["zz-new-key"] != "<b>hi</b>" {
		t.Fatalf("stored = %+v", sp)
	}
	page = kid.get(base + "/game")
	if !strings.Contains(page.body, "zz-new-key=&lt;b&gt;hi&lt;/b&gt;") || strings.Contains(page.body, "<b>hi</b>") {
		t.Fatal("the extra lines are not escaped on the page")
	}
	if !strings.Contains(e.audit(), "server.game_settings") {
		t.Fatal("the change is not in the audit log")
	}

	// The start carries it.
	if r := kid.postForm(base+"/start", nil); r.status != http.StatusSeeOther {
		t.Fatalf("start: %d", r.status)
	}
	e.settle()
	spec, _, ok := e.rt.Container(e.mgr.ContainerName(sv[0].ID))
	if !ok {
		t.Fatal("no container")
	}
	var custom string
	for _, kv := range spec.Env {
		if strings.HasPrefix(kv, "CUSTOM_SERVER_PROPERTIES=") {
			custom = kv
		}
	}
	if !strings.Contains(custom, "\nview-distance=12\n") || !strings.Contains(custom, "\nenable-command-block=false\n") || !strings.HasSuffix(custom, "white-list=true") {
		t.Fatalf("container settings = %q", custom)
	}

	// The parent opens command blocks; now the kid can turn them on.
	if r := kid.postForm("/settings", settingsForm(func(f url.Values) { f.Set("allow_command_blocks", "1") })); r.status != http.StatusForbidden {
		t.Fatalf("kid opened a gate: %d", r.status)
	}
	if r := parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("allow_command_blocks", "1") })); r.status != http.StatusSeeOther {
		t.Fatalf("parent opens the gate: %d", r.status)
	}
	if r := kid.postForm(base+"/game", form(func(f url.Values) { f.Set("has.enable-command-block", "1"); f.Set("p.enable-command-block", "true") })); r.status != http.StatusSeeOther {
		t.Fatalf("command blocks with the gate open: %d", r.status)
	}
}
