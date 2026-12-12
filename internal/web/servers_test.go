package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TysonLabs/blockyard/internal/chatlog"
	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/store"
)

// settle waits until no server worker is active.
func (e *env) settle() {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !e.mgr.Idle() {
		if time.Now().After(deadline) {
			e.t.Fatal("workers did not settle")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func settingsForm(change func(url.Values)) url.Values {
	f := url.Values{
		"eula_accepted": {"1"}, "max_servers": {"5"}, "max_running": {"2"}, "max_memory_mb": {"4096"},
		"port_first": {"25565"}, "port_count": {"10"}, "image": {"itzg/minecraft-server:stable"}, "public_host": {""},
	}
	if change != nil {
		change(f)
	}
	return f
}

func serverFields(name string, change func(url.Values)) url.Values {
	f := url.Values{
		"name": {name}, "kind": {"paper"}, "version": {"LATEST"}, "memory_mb": {"2048"}, "max_players": {"10"},
		"mode": {"survival"}, "difficulty": {"normal"}, "motd": {""}, "allow_list": {"Steve\nAlex"}, "operators": {"Steve"},
	}
	if change != nil {
		change(f)
	}
	return f
}

func TestServers_SetupThenKidRunsAServer(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)

	// Before the parent accepts the EULA there is nothing to create.
	if r := kid.get("/"); r.status != http.StatusOK || !strings.Contains(r.body, "A parent must finish the setup") || strings.Contains(r.body, `href="/servers/new"`) {
		t.Fatalf("kid home before setup: %d", r.status)
	}
	if r := parent.get("/"); !strings.Contains(r.body, `href="/settings"`) {
		t.Fatal("parent home does not point to Settings")
	}
	if r := kid.postForm("/servers", serverFields("Survival", nil)); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "accept the Minecraft EULA") {
		t.Fatalf("create before the EULA: %d", r.status)
	}

	// The parent sets the limits. The kid cannot.
	if r := kid.postForm("/settings", settingsForm(nil)); r.status != http.StatusForbidden {
		t.Fatalf("kid saved settings: %d", r.status)
	}
	if r := parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("max_running", "0") })); r.status != http.StatusUnprocessableEntity ||
		!strings.Contains(r.body, "A limit is outside its allowed range") {
		t.Fatalf("bad settings: %d", r.status)
	}
	if r := parent.postForm("/settings", settingsForm(func(f url.Values) { f.Set("max_running", "1"); f.Set("public_host", "mc.example.net") })); r.status != http.StatusSeeOther {
		t.Fatalf("save settings: %d %s", r.status, r.body)
	}

	// A refused form shows again with what was typed.
	r := kid.postForm("/servers", serverFields("Survival", func(f url.Values) { f.Set("allow_list", "Steve\nnot a name!"); f.Set("motd", "Welcome all") }))
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "A player name is not valid") ||
		!strings.Contains(r.body, `value="Welcome all"`) || !strings.Contains(r.body, "not a name!") {
		t.Fatalf("refused create: %d", r.status)
	}
	// Fabric is locked until a parent allows it, on the form and on the server.
	if r := kid.get("/servers/new"); !strings.Contains(r.body, "Fabric (a parent must allow it)") {
		t.Fatal("the form does not mark Fabric as locked")
	}
	if r := kid.postForm("/servers", serverFields("Modded", func(f url.Values) { f.Set("kind", "fabric") })); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("fabric without permission: %d", r.status)
	}

	r = kid.postForm("/servers", serverFields("Survival", nil))
	if r.status != http.StatusSeeOther || r.location != "/servers/1" {
		t.Fatalf("create: %d %q", r.status, r.location)
	}
	page := kid.get("/servers/1")
	if page.status != http.StatusOK || !strings.Contains(page.body, "Stopped") || !strings.Contains(page.body, "mc.example.net") ||
		!strings.Contains(page.body, "Steve, Alex") || !strings.Contains(page.body, `action="/servers/1/start"`) {
		t.Fatalf("server page: %d", page.status)
	}

	if r := kid.postForm("/servers/1/start", nil); r.status != http.StatusSeeOther {
		t.Fatalf("start: %d", r.status)
	}
	e.settle()
	name := e.mgr.ContainerName(1)
	spec, running, ok := e.rt.Container(name)
	if !ok || !running || spec.Ports[0].Host != 25565 {
		t.Fatalf("container after start: %v %v %+v", ok, running, spec.Ports)
	}
	page = kid.get("/servers/1")
	if !strings.Contains(page.body, "Starting") || !strings.Contains(page.body, "data-refresh") || !strings.Contains(page.body, `action="/servers/1/stop"`) {
		t.Fatal("server page while starting lacks the status, the refresh or the Stop button")
	}
	e.rt.SetHealth(name, "healthy")
	if page = kid.get("/servers/1"); !strings.Contains(page.body, "Running") || strings.Contains(page.body, "data-refresh") {
		t.Fatal("server page when running")
	}

	// The running limit is 1: a second server cannot start.
	if r := kid.postForm("/servers", serverFields("Creative", nil)); r.location != "/servers/2" {
		t.Fatalf("second create: %d %q", r.status, r.location)
	}
	r = kid.postForm("/servers/2/start", nil)
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "The limit on servers running at once is reached") {
		t.Fatalf("start past the limit: %d", r.status)
	}
	e.settle()
	if e.rt.RunningCount() != 1 {
		t.Fatalf("%d containers run, the limit is 1", e.rt.RunningCount())
	}

	// Change, restart, stop.
	if r := kid.postForm("/servers/1", serverFields("Survival", func(f url.Values) { f.Set("difficulty", "hard") })); r.status != http.StatusSeeOther {
		t.Fatalf("change: %d %s", r.status, r.body)
	}
	if r := kid.postForm("/servers/1/restart", nil); r.status != http.StatusSeeOther {
		t.Fatalf("restart: %d", r.status)
	}
	e.settle()
	spec, _, _ = e.rt.Container(name)
	if !strings.Contains(strings.Join(spec.Env, " "), "DIFFICULTY=hard") {
		t.Fatalf("restart did not apply the change: %v", spec.Env)
	}
	if r := kid.postForm("/servers/1/stop", nil); r.status != http.StatusSeeOther {
		t.Fatalf("stop: %d", r.status)
	}
	e.settle()
	if e.rt.RunningCount() != 0 {
		t.Fatal("the server still runs after stop")
	}
	if r := kid.postForm("/servers/1/restart", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("restart of a stopped server: %d", r.status)
	}

	audit := e.audit()
	for _, want := range []string{
		"dana settings.change settings", "kiddo server.create #1 Survival", "kiddo server.start #1 Survival",
		"kiddo server.change #1 Survival", "kiddo server.restart #1 Survival", "kiddo server.stop #1 Survival",
	} {
		if !strings.Contains(audit, want) {
			t.Errorf("audit lacks %q:\n%s", want, audit)
		}
	}
	if strings.Contains(audit, "server.start #2") {
		t.Errorf("a refused start was audited as a start:\n%s", audit)
	}
}

func TestServers_DeleteKeepsTheWorldAndOnlyAParentPurges(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	parent := e.signedIn("dana", parentPW)
	parent.postForm("/settings", settingsForm(nil))
	kid.postForm("/servers", serverFields("Survival", nil))
	kid.postForm("/servers/1/start", nil)
	e.settle()
	volume := e.mgr.VolumeName(1)
	if !e.rt.HasVolume(volume) {
		t.Fatal("no world volume after start")
	}

	if r := kid.postForm("/servers/1/delete", nil); r.status != http.StatusSeeOther || r.location != "/" {
		t.Fatalf("delete: %d %q", r.status, r.location)
	}
	e.settle()
	if e.rt.RunningCount() != 0 || !e.rt.HasVolume(volume) {
		t.Fatalf("after delete: %d running, world kept %v", e.rt.RunningCount(), e.rt.HasVolume(volume))
	}
	if r := kid.get("/servers/1"); r.status != http.StatusNotFound {
		t.Fatalf("deleted server page: %d", r.status)
	}
	if r := kid.postForm("/servers/1/start", nil); r.status != http.StatusNotFound {
		t.Fatalf("start of a deleted server: %d", r.status)
	}
	if r := kid.get("/"); strings.Contains(r.body, `href="/servers/1"`) {
		t.Fatal("deleted server still on the home page")
	}

	// The kid can neither see nor purge deleted servers.
	if r := kid.get("/trash"); r.status != http.StatusForbidden {
		t.Fatalf("kid opened the deleted servers: %d", r.status)
	}
	if r := kid.postForm("/trash/1/purge", nil); r.status != http.StatusForbidden || !e.rt.HasVolume(volume) {
		t.Fatalf("kid purge: %d, world kept %v", r.status, e.rt.HasVolume(volume))
	}
	if r := kid.postForm("/trash/1/restore", nil); r.status != http.StatusForbidden {
		t.Fatalf("kid restore: %d", r.status)
	}

	if r := parent.get("/trash"); !strings.Contains(r.body, "Survival") || !strings.Contains(r.body, `action="/trash/1/purge"`) {
		t.Fatal("parent trash page lacks the server")
	}
	if r := parent.postForm("/trash/1/restore", nil); r.status != http.StatusSeeOther {
		t.Fatalf("restore: %d", r.status)
	}
	if r := kid.get("/servers/1"); r.status != http.StatusOK {
		t.Fatalf("restored server page: %d", r.status)
	}
	if r := parent.postForm("/trash/1/purge", nil); r.status != http.StatusUnprocessableEntity || !e.rt.HasVolume(volume) {
		t.Fatalf("purge of a live server: %d, world kept %v", r.status, e.rt.HasVolume(volume))
	}
	kid.postForm("/servers/1/delete", nil)
	e.settle()

	// When Docker does not answer, the purge fails and is not recorded.
	e.rt.Set(func(f *runtime.Fake) { f.Down = true })
	if r := parent.postForm("/trash/1/purge", nil); r.status != http.StatusInternalServerError {
		t.Fatalf("purge with docker down: %d", r.status)
	}
	e.rt.Set(func(f *runtime.Fake) { f.Down = false })
	if sv, _ := e.store.ServerByID(context.Background(), 1); sv.PurgedAt != 0 {
		t.Fatal("a failed purge was recorded")
	}
	if r := parent.postForm("/trash/1/purge", nil); r.status != http.StatusSeeOther || e.rt.HasVolume(volume) {
		t.Fatalf("purge: %d, world kept %v", r.status, e.rt.HasVolume(volume))
	}
	if r := parent.postForm("/trash/1/restore", nil); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("restore after purge: %d", r.status)
	}
	if r := parent.postForm("/trash/99/purge", nil); r.status != http.StatusNotFound {
		t.Fatalf("purge of an unknown server: %d", r.status)
	}
	audit := e.audit()
	for _, want := range []string{"kiddo server.delete #1 Survival world kept", "dana server.restore #1 Survival", "dana server.purge #1 Survival world deleted"} {
		if !strings.Contains(audit, want) {
			t.Errorf("audit lacks %q:\n%s", want, audit)
		}
	}
}

// Log lines carry text typed by players. They must reach the page as text.
func TestServers_LogLinesAndStatusAreEscaped(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	e.signedIn("dana", parentPW).postForm("/settings", settingsForm(nil))
	kid.postForm("/servers", serverFields("Survival", nil))
	kid.postForm("/servers/1/start", nil)
	e.settle()
	e.rt.AddLog(e.mgr.ContainerName(1), `[12:00:00 INFO]: <Steve> <script>alert(1)</script><img src=x onerror=alert(2)> {{7*7}} x-data="{a:1}"`)

	r := kid.get("/servers/1")
	if r.status != http.StatusOK {
		t.Fatalf("server page: %d", r.status)
	}
	if strings.Contains(r.body, "<script>alert(1)</script>") || strings.Contains(r.body, "<img src=x") {
		t.Fatal("a log line reached the page as markup")
	}
	if !strings.Contains(r.body, "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(r.body, "{{7*7}}") {
		t.Fatal("the log line is not on the page as text")
	}
	// No Alpine attribute on the page may hold the log text.
	for _, attr := range []string{`x-data="{a:1}"`} {
		if strings.Contains(r.body, attr) {
			t.Fatalf("log text became an attribute: %s", attr)
		}
	}

	// Docker away: the page says the state is unknown and does not say "Stopped".
	e.rt.Set(func(f *runtime.Fake) { f.Down = true })
	r = kid.get("/servers/1")
	if r.status != http.StatusOK || !strings.Contains(r.body, "Unknown") || !strings.Contains(r.body, "Docker is not answering") || strings.Contains(r.body, ">Stopped<") {
		t.Fatalf("server page with docker down: %d", r.status)
	}
	if home := kid.get("/"); !strings.Contains(home.body, "Docker is not answering") {
		t.Fatal("home page with docker down does not say so")
	}
}

func TestServers_PathIDsAreStrict(t *testing.T) {
	e := newEnvWithFamily(t)
	kid := e.signedIn("kiddo", kidPW)
	e.signedIn("dana", parentPW).postForm("/settings", settingsForm(nil))
	kid.postForm("/servers", serverFields("Survival", nil))
	for _, p := range []string{"/servers/01", "/servers/+1", "/servers/1%20", "/servers/0", "/servers/-1", "/servers/2", "/servers/abc"} {
		if r := kid.get(p); r.status != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, r.status)
		}
	}
	if r := kid.get("/servers/1/edit"); r.status != http.StatusOK || !strings.Contains(r.body, `value="Survival"`) {
		t.Fatalf("edit page: %d", r.status)
	}
	// The store read fails: the page is an error, not an empty list.
	e.store.Close()
	if r := kid.get("/"); r.status == http.StatusOK && strings.Contains(r.body, "No Minecraft servers yet") {
		t.Fatal("a failed read was shown as an empty list")
	}
}

// The chat archive is for a parent only, shows what the archive holds as
// plain text, and keeps a wrong filter from widening the list.
func TestChat_PageFiltersAndWatchWords(t *testing.T) {
	e := newEnvWithFamily(t)
	kid, parent := e.signedIn("kiddo", kidPW), e.signedIn("dana", parentPW)
	ctx := context.Background()
	if r := parent.postForm("/settings", settingsForm(nil)); r.status != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.status)
	}
	if r := kid.postForm("/servers", serverFields("Chatty", nil)); r.status != http.StatusSeeOther {
		t.Fatalf("create: %d", r.status)
	}
	list, err := e.store.ListServers(ctx, false)
	if err != nil || len(list) != 1 {
		t.Fatalf("servers: %v, %v", list, err)
	}
	sv := list[0].ID
	base := time.Now().Add(-time.Hour).UnixNano()
	rows := []store.ChatRow{
		{AtNs: base + 1, Event: chatlog.Event{Kind: chatlog.Chat, Player: "Steve", Body: "hello <script>alert(1)</script>"}},
		{AtNs: base + 2, Event: chatlog.Event{Kind: chatlog.Private, Player: "Alex", Target: "Steve", Body: "what is your address"}},
	}
	if _, err := e.store.AppendChat(ctx, sv, rows, base+2); err != nil {
		t.Fatal(err)
	}

	// A server manager cannot read it or change the watch words.
	if r := kid.get("/chat"); r.status != http.StatusForbidden {
		t.Fatalf("manager GET /chat = %d, want 403", r.status)
	}
	if r := kid.postForm("/chat/words", url.Values{"word": {"address"}}); r.status != http.StatusForbidden {
		t.Fatalf("manager POST /chat/words = %d, want 403", r.status)
	}
	// Nor see it in the menu.
	if r := kid.get("/"); strings.Contains(r.body, `href="/chat"`) {
		t.Error("the manager's menu links to the chat archive")
	}

	r := parent.get("/chat")
	if r.status != http.StatusOK || !strings.Contains(r.body, "what is your address") || !strings.Contains(r.body, "Chatty") {
		t.Fatalf("parent GET /chat = %d, entries missing", r.status)
	}
	if strings.Contains(r.body, "<script>alert(1)</script>") || !strings.Contains(r.body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("chat text is not escaped on the page")
	}

	if r := parent.postForm("/chat/words", url.Values{"word": {"<b>"}}); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("bad watch word = %d, want 422", r.status)
	}
	if r := parent.postForm("/chat/words", url.Values{"word": {"address"}}); r.status != http.StatusSeeOther {
		t.Fatalf("add watch word = %d, want 303", r.status)
	}
	r = parent.get("/chat?watch=1")
	if !strings.Contains(r.body, "what is your address") || strings.Contains(r.body, "hello &lt;script") || !strings.Contains(r.body, "watch word: address") {
		t.Errorf("watch filter: status %d, wrong entries", r.status)
	}
	if r := parent.get("/chat?kind=private&player=steve"); !strings.Contains(r.body, "what is your address") || strings.Contains(r.body, "hello &lt;script") {
		t.Error("kind and player filter shows the wrong entries")
	}
	// The way back from an older page keeps the filter.
	if r := parent.get("/chat?kind=private&before=9000000000000000000.9"); r.status != http.StatusOK || !strings.Contains(r.body, `href="/chat?kind=private"`) {
		t.Errorf("first-page link on a filtered older page: status %d", r.status)
	}
	// A filter value that is not valid is refused, not dropped.
	for _, q := range []string{
		"server=abc", "kind=bogus", "before=1", "before=x.y", "server=-1",
		"watch=0", "watch=", "watch=1&watch=1", "kind=private&kind=bogus",
	} {
		if r := parent.get("/chat?" + q); r.status != http.StatusBadRequest {
			t.Errorf("GET /chat?%s = %d, want 400", q, r.status)
		}
	}
	if r := parent.postForm("/chat/words/remove", url.Values{"word": {"address"}}); r.status != http.StatusSeeOther {
		t.Fatalf("remove watch word = %d, want 303", r.status)
	}
	// A running server whose log is being read has no warning; the page
	// warns only while the reading has not started or has stopped.
	if r := kid.postForm(fmt.Sprintf("/servers/%d/start", sv), nil); r.status != http.StatusSeeOther {
		t.Fatalf("start: %d", r.status)
	}
	e.settle()
	e.rt.AddLog(e.mgr.ContainerName(sv), "[10:00:00 INFO]: <Steve> live line")
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := parent.get("/chat")
		if strings.Contains(r.body, "live line") && !strings.Contains(r.body, "is not being read") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a followed server: live line shown %v, warning shown %v",
				strings.Contains(r.body, "live line"), strings.Contains(r.body, "is not being read"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The server page tells the manager that chat is recorded.
	if r := kid.get(fmt.Sprintf("/servers/%d", sv)); !strings.Contains(r.body, "Chat on this server is recorded") {
		t.Error("the server page does not say that chat is recorded")
	}
}
