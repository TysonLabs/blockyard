package archive

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/TysonLabs/blockyard/internal/chatlog"
	"github.com/TysonLabs/blockyard/internal/runtime"
	"github.com/TysonLabs/blockyard/internal/servers"
	"github.com/TysonLabs/blockyard/internal/store"
)

type fixture struct {
	t   *testing.T
	st  *store.Store
	rt  *runtime.Fake
	mgr *servers.Manager
	arc *Archiver
	kid store.Actor
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	set := store.DefaultSettings()
	set.EULAAccepted, set.MaxRunning = true, 5
	if _, err := st.SaveSettings(ctx, store.Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt := runtime.NewFake()
	mgr, err := servers.New(ctx, st, rt, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	arc := New(st, rt, mgr.ContainerName, log)
	arc.syncEvery, arc.retryAfter = 5*time.Millisecond, 5*time.Millisecond
	mgr.SetBeforeRemove(arc.Drain)
	return &fixture{t: t, st: st, rt: rt, mgr: mgr, arc: arc, kid: store.Actor{Name: "kiddo"}}
}

// run starts the archiver and returns the function that stops it.
func (f *fixture) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.arc.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func (f *fixture) started(name string) *store.Server {
	f.t.Helper()
	ctx := context.Background()
	sv, err := f.st.CreateServer(ctx, f.kid, store.ServerInput{Name: name, Kind: store.KindPaper, Version: "LATEST", MemoryMB: 2048, Difficulty: "normal", Mode: "survival", MaxPlayers: 10})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		f.t.Fatal(err)
	}
	f.settle()
	return sv
}

func (f *fixture) settle() {
	f.t.Helper()
	f.until("workers settle", f.mgr.Idle)
}

func (f *fixture) until(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (f *fixture) bodies(filter store.ChatFilter) []string {
	f.t.Helper()
	rows, _, err := f.st.ListChat(context.Background(), filter)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- { // oldest first
		out = append(out, string(rows[i].Kind)+":"+rows[i].Player+":"+rows[i].Body)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestFollow_StoresEventsAsTheyAreWritten(t *testing.T) {
	f := newFixture(t)
	sv := f.started("Survival")
	name := f.mgr.ContainerName(sv.ID)
	stop := f.run()
	defer stop()

	f.rt.AddLog(name, "[10:00:00 INFO]: Done (8.8s)! For help, type \"help\"")
	f.rt.AddLog(name, "\x1b[0;39m[10:00:01 INFO]: <Steve> hello")
	f.rt.AddLog(name, "[10:00:02 INFO]: Steve issued server command: /msg Alex secret")
	f.until("two events", func() bool { return len(f.bodies(store.ChatFilter{})) == 2 })
	want := []string{"chat:Steve:hello", "private:Steve:secret"}
	if got := f.bodies(store.ChatFilter{}); !equal(got, want) {
		t.Fatalf("archive = %v, want %v", got, want)
	}
	if !f.arc.Connected(sv.ID) {
		t.Error("the follower does not report that it is connected")
	}
}

// Blockyard stops and starts again while the server keeps running. Lines
// written meanwhile are read afterwards, and nothing is stored twice.
func TestFollow_ContinuesAfterARestartOfBlockyard(t *testing.T) {
	f := newFixture(t)
	sv := f.started("Survival")
	name := f.mgr.ContainerName(sv.ID)
	stop := f.run()
	f.rt.AddLog(name, "[10:00:01 INFO]: <Steve> one")
	f.until("first event", func() bool { return len(f.bodies(store.ChatFilter{})) == 1 })
	stop()

	f.rt.AddLog(name, "[10:00:02 INFO]: <Steve> two, while Blockyard was down")
	stop = f.run()
	defer stop()
	f.rt.AddLog(name, "[10:00:03 INFO]: <Steve> three")
	f.until("three events", func() bool { return len(f.bodies(store.ChatFilter{})) >= 3 })
	want := []string{"chat:Steve:one", "chat:Steve:two, while Blockyard was down", "chat:Steve:three"}
	if got := f.bodies(store.ChatFilter{}); !equal(got, want) {
		t.Fatalf("archive = %v, want %v", got, want)
	}
}

// The log goes away with the container. What was written just before a
// stop, a restart or a delete must be in the archive all the same, even
// when no follower is running.
func TestStopRestartDelete_KeepTheLastLines(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.started("Survival")
	name := f.mgr.ContainerName(sv.ID)

	f.rt.AddLog(name, "[10:00:01 INFO]: <Steve> said just before the restart")
	if err := f.mgr.Restart(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.rt.AddLog(name, "[10:00:02 INFO]: <Steve> said just before the stop")
	if err := f.mgr.Stop(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if err := f.mgr.Start(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.rt.AddLog(name, "[10:00:03 INFO]: <Steve> said just before the delete")
	if err := f.mgr.Delete(ctx, f.kid, sv.ID); err != nil {
		t.Fatal(err)
	}
	f.settle()

	want := []string{"chat:Steve:said just before the restart", "chat:Steve:said just before the stop", "chat:Steve:said just before the delete"}
	if got := f.bodies(store.ChatFilter{}); !equal(got, want) {
		t.Fatalf("archive = %v, want %v", got, want)
	}
	// The archive outlives the server and its world.
	if err := f.mgr.Purge(ctx, store.Actor{Name: "parent"}, sv.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies(store.ChatFilter{ServerID: sv.ID}); !equal(got, want) {
		t.Fatalf("archive after the purge = %v, want %v", got, want)
	}
}

// When the runtime does not answer, the stop is not finished: the
// container and its unread log stay.
func TestDrain_FailureKeepsTheContainer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	sv := f.started("Survival")
	name := f.mgr.ContainerName(sv.ID)
	f.rt.AddLog(name, "[10:00:01 INFO]: <Steve> must not be lost")
	f.st.Close() // the archive cannot be written
	if err := f.arc.Drain(ctx, sv.ID); err == nil {
		t.Fatal("Drain reported success with a closed database")
	}
	if _, _, ok := f.rt.Container(name); !ok {
		t.Fatal("the container is gone")
	}
}

func TestFilters(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	a, b := f.started("Alpha"), f.started("Beta")
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixNano()
	ev := func(k chatlog.Kind, p, target, body string) chatlog.Event {
		return chatlog.Event{Kind: k, Player: p, Target: target, Body: body}
	}
	if _, err := f.st.AppendChat(ctx, a.ID, []store.ChatRow{
		{AtNs: base + 1, Event: ev(chatlog.Chat, "Steve", "", "hello there")},
		{AtNs: base + 2, Event: ev(chatlog.Private, "Alex", "Steve", "what is your ADDRESS")},
		{AtNs: base + 3, Event: ev(chatlog.Join, "Herobrine", "", "")},
	}, base+3); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AppendChat(ctx, b.ID, []store.ChatRow{{AtNs: base + 4, Event: ev(chatlog.Chat, "Alex", "", "50% off_sale")}}, base+4); err != nil {
		t.Fatal(err)
	}
	parent := store.Actor{Name: "parent"}
	if err := f.st.AddWatchWord(ctx, parent, "Address"); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		f    store.ChatFilter
		want []string
	}{
		"all":                   {store.ChatFilter{}, []string{"chat:Steve:hello there", "private:Alex:what is your ADDRESS", "join:Herobrine:", "chat:Alex:50% off_sale"}},
		"server":                {store.ChatFilter{ServerID: b.ID}, []string{"chat:Alex:50% off_sale"}},
		"player":                {store.ChatFilter{Player: "steve"}, []string{"chat:Steve:hello there", "private:Alex:what is your ADDRESS"}},
		"kind":                  {store.ChatFilter{Kind: chatlog.Private}, []string{"private:Alex:what is your ADDRESS"}},
		"text":                  {store.ChatFilter{Text: "HELLO"}, []string{"chat:Steve:hello there"}},
		"text is not a pattern": {store.ChatFilter{Text: "%"}, []string{"chat:Alex:50% off_sale"}},
		"watch only":            {store.ChatFilter{WatchOnly: true}, []string{"private:Alex:what is your ADDRESS"}},
	}
	for name, c := range cases {
		if got := f.bodies(c.f); !equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
	rows, more, err := f.st.ListChat(ctx, store.ChatFilter{Limit: 3})
	if err != nil || !more || len(rows) != 3 {
		t.Fatalf("first page: %d rows, more %v, err %v", len(rows), more, err)
	}
	last := rows[2]
	rest, more, err := f.st.ListChat(ctx, store.ChatFilter{Limit: 3, BeforeAtNs: last.AtNs, BeforeID: last.ID})
	if err != nil || more || len(rest) != 1 || rest[0].Body != "hello there" {
		t.Fatalf("second page: %+v, more %v, err %v", rest, more, err)
	}
	if rows[2].Hit != "Address" || rows[0].Hit != "" {
		t.Errorf("watch hits: %q, %q", rows[2].Hit, rows[0].Hit)
	}
	if n, err := f.st.CountWatchHits(ctx, base); err != nil || n != 1 {
		t.Errorf("CountWatchHits = %d, %v", n, err)
	}
}
