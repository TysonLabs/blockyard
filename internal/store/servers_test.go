package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func acceptEULA(t *testing.T, s *Store, change func(*Settings)) Settings {
	t.Helper()
	set, err := s.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	set.EULAAccepted = true
	if change != nil {
		change(&set)
	}
	out, err := s.SaveSettings(context.Background(), Actor{Name: "parent"}, set)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func input(name string) ServerInput {
	return ServerInput{Name: name, Kind: KindPaper, Version: "latest", MemoryMB: 2048, Difficulty: "normal", Mode: "survival", MaxPlayers: 10}
}

func TestSettings_DefaultsSaveAndAudit(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	set, err := s.Settings(ctx)
	if err != nil || set != DefaultSettings() {
		t.Fatalf("fresh settings = %+v, %v", set, err)
	}
	if set.EULAAccepted || set.AllowPartialChat {
		t.Fatal("a new install must not accept the EULA or allow partial chat logging by itself")
	}

	next := set
	next.EULAAccepted, next.MaxRunning, next.PublicHost = true, 3, " mc.example.net "
	if _, err := s.SaveSettings(ctx, Actor{Name: "dana"}, next); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Settings(ctx)
	if !got.EULAAccepted || got.MaxRunning != 3 || got.PublicHost != "mc.example.net" {
		t.Fatalf("saved settings = %+v", got)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 10)
	if len(rows) != 1 || rows[0].Action != "settings.change" || rows[0].ActorName != "dana" ||
		rows[0].Detail != "eula_accepted=0→1, max_running=2→3, public_host=→mc.example.net" {
		t.Fatalf("audit = %+v", rows)
	}
	// Saving the same values again writes no audit row.
	if _, err := s.SaveSettings(ctx, Actor{Name: "dana"}, got); err != nil {
		t.Fatal(err)
	}
	if rows, _, _ := s.ListAudit(ctx, 0, 10); len(rows) != 1 {
		t.Fatalf("an unchanged save wrote an audit row: %d rows", len(rows))
	}
}

func TestSettings_RefusesOutOfRange(t *testing.T) {
	s := openTest(t)
	cases := map[string]struct {
		change func(*Settings)
		want   error
	}{
		"image with shell text": {func(x *Settings) { x.Image = "itzg/minecraft-server; rm -rf /" }, ErrBadImage},
		"empty image":           {func(x *Settings) { x.Image = "" }, ErrBadImage},
		"host with port":        {func(x *Settings) { x.PublicHost = "mc.example.net:25565" }, ErrBadPublicHost},
		"host with markup":      {func(x *Settings) { x.PublicHost = "<b>x</b>" }, ErrBadPublicHost},
		"zero servers":          {func(x *Settings) { x.MaxServers = 0 }, ErrBadLimit},
		"too many running":      {func(x *Settings) { x.MaxRunning = MaxRunningCeiling + 1 }, ErrBadLimit},
		"tiny memory":           {func(x *Settings) { x.MaxMemoryMB = 512 }, ErrBadLimit},
		"privileged port":       {func(x *Settings) { x.PortFirst = 80 }, ErrBadPortRange},
		"range past 65535":      {func(x *Settings) { x.PortFirst, x.PortCount = 65530, 10 }, ErrBadPortRange},
		"zero ports":            {func(x *Settings) { x.PortCount = 0 }, ErrBadLimit},
	}
	for name, c := range cases {
		set := DefaultSettings()
		c.change(&set)
		if _, err := s.SaveSettings(context.Background(), Actor{Name: "p"}, set); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	if got, _ := s.Settings(context.Background()); got != DefaultSettings() {
		t.Fatalf("a refused save changed the settings: %+v", got)
	}
}

// A stored limit that cannot be read must stop the read, not fall back to
// the default.
func TestSettings_UnreadableValueFailsClosed(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	for _, row := range [][2]string{{"max_running", "lots"}, {"eula_accepted", "yes"}, {"max_running", "9999"}} {
		if _, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO settings (key, value, updated_at) VALUES (?, ?, 0)", row[0], row[1]); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Settings(ctx); err == nil {
			t.Errorf("settings with %s=%q were read without an error", row[0], row[1])
		}
		if _, err := s.CreateServer(ctx, Actor{Name: "kid"}, input("Any")); err == nil {
			t.Errorf("a server was created while %s=%q could not be read", row[0], row[1])
		}
		s.db.ExecContext(ctx, "DELETE FROM settings")
	}
}

func TestInstanceID_IsStable(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	a, err := s.InstanceID(ctx)
	if err != nil || len(a) != 8 {
		t.Fatalf("instance id %q, %v", a, err)
	}
	if b, _ := s.InstanceID(ctx); b != a {
		t.Fatalf("instance id changed: %q then %q", a, b)
	}
	// It is not a setting a parent edits: saving settings keeps it.
	acceptEULA(t, s, nil)
	if b, _ := s.InstanceID(ctx); b != a {
		t.Fatalf("instance id changed after a settings save: %q then %q", a, b)
	}
}

func TestCreateServer_Rules(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	kid := Actor{Name: "kiddo"}

	if _, err := s.CreateServer(ctx, kid, input("Survival")); !errors.Is(err, ErrEULA) {
		t.Fatalf("create before the EULA: %v", err)
	}
	acceptEULA(t, s, func(x *Settings) { x.MaxServers, x.PortFirst, x.PortCount = 3, 30000, 3 })

	a, err := s.CreateServer(ctx, kid, input("  Survival   World "))
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "Survival World" || a.Version != "LATEST" || a.Port != 30000 || a.Desired != DesiredStopped || a.Deleted() {
		t.Fatalf("created server = %+v", a)
	}

	bad := map[string]struct {
		change func(*ServerInput)
		want   error
	}{
		"same name, other case":  {func(i *ServerInput) { i.Name = "survival world" }, ErrServerNameTaken},
		"markup in name":         {func(i *ServerInput) { i.Name = "<script>alert(1)</script>" }, ErrBadServerName},
		"short name":             {func(i *ServerInput) { i.Name = "ab" }, ErrBadServerName},
		"unknown type":           {func(i *ServerInput) { i.Kind = "forge" }, ErrBadKind},
		"fabric not allowed":     {func(i *ServerInput) { i.Kind = KindFabric }, ErrKindNotAllowed},
		"version with spaces":    {func(i *ServerInput) { i.Version = "1.21 --flag" }, ErrBadVersion},
		"memory over the limit":  {func(i *ServerInput) { i.MemoryMB = 8192 }, ErrBadMemory},
		"memory under the floor": {func(i *ServerInput) { i.MemoryMB = 256 }, ErrBadMemory},
		"two-line message":       {func(i *ServerInput) { i.MOTD = "hi\nEULA=FALSE" }, ErrBadMOTD},
		"variable in message":    {func(i *ServerInput) { i.MOTD = "${CFG_SECRET}" }, ErrBadMOTD},
		"long message":           {func(i *ServerInput) { i.MOTD = strings.Repeat("x", 60) }, ErrBadMOTD},
		"bad difficulty":         {func(i *ServerInput) { i.Difficulty = "nightmare" }, ErrBadGameRule},
		"bad mode":               {func(i *ServerInput) { i.Mode = "spectator" }, ErrBadGameRule},
		"no players":             {func(i *ServerInput) { i.MaxPlayers = 0 }, ErrBadGameRule},
		"player with comma":      {func(i *ServerInput) { i.AllowList = []string{"Steve,Alex"} }, ErrBadPlayerName},
		"operator with markup":   {func(i *ServerInput) { i.Operators = []string{"<b>"} }, ErrBadPlayerName},
		"operator not allowed":   {func(i *ServerInput) { i.AllowList, i.Operators = []string{"Steve"}, []string{"steve", "Herobrine"} }, ErrOperatorNotAllowed},
	}
	for name, c := range bad {
		in := input("Other")
		c.change(&in)
		if _, err := s.CreateServer(ctx, kid, in); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}

	in := input("Creative")
	in.AllowList = []string{" Steve ", "alex_99", "STEVE", ""}
	b, err := s.CreateServer(ctx, kid, in)
	if err != nil {
		t.Fatal(err)
	}
	if b.Port != 30001 || strings.Join(b.AllowList, ",") != "Steve,alex_99" {
		t.Fatalf("second server = %+v", b)
	}
	if _, err := s.CreateServer(ctx, kid, input("Third")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateServer(ctx, kid, input("Fourth")); !errors.Is(err, ErrServerLimit) {
		t.Fatalf("create past the limit: %v", err)
	}

	// The port range can run out before the server limit does.
	acceptEULA(t, s, func(x *Settings) { x.MaxServers = 10 })
	if _, err := s.CreateServer(ctx, kid, input("Fourth")); !errors.Is(err, ErrNoFreePort) {
		t.Fatalf("create with no free port: %v", err)
	}

	// A parent can allow the other types.
	acceptEULA(t, s, func(x *Settings) { x.AllowPartialChat, x.PortCount = true, 10 })
	in = input("Modded")
	in.Kind = KindFabric
	if _, err := s.CreateServer(ctx, kid, in); err != nil {
		t.Fatalf("fabric after the parent allowed it: %v", err)
	}

	list, err := s.ListServers(ctx, false)
	if err != nil || len(list) != 4 {
		t.Fatalf("list = %d servers, %v", len(list), err)
	}
	if got := strings.Join(auditActions(t, s), ","); strings.Count(got, "server.create") != 4 {
		t.Fatalf("audit = %s", got)
	}
}

func TestSetDesired_RunningLimitHoldsUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, func(x *Settings) { x.MaxServers, x.MaxRunning = 10, 2 })
	var ids []int64
	for _, n := range []string{"One", "Two", "Three", "Four", "Five", "Six"} {
		sv, err := s.CreateServer(ctx, Actor{Name: "kid"}, input("Server "+n))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sv.ID)
	}
	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	start := make(chan struct{})
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = s.SetDesired(ctx, Actor{Name: "kid"}, id, DesiredRunning)
		}()
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrRunningLimit):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 2 {
		t.Fatalf("%d servers were allowed to run at once, the limit is 2", ok)
	}

	// Starting one that already runs is not a new start, so it passes.
	var running int64
	for i, err := range errs {
		if err == nil {
			running = ids[i]
		}
	}
	if _, err := s.SetDesired(ctx, Actor{Name: "kid"}, running, DesiredRunning); err != nil {
		t.Fatalf("start of a running server: %v", err)
	}
	// Stopping one makes room.
	if _, err := s.SetDesired(ctx, Actor{Name: "kid"}, running, DesiredStopped); err != nil {
		t.Fatal(err)
	}
	for i, err := range errs {
		if err != nil {
			if _, err := s.SetDesired(ctx, Actor{Name: "kid"}, ids[i], DesiredRunning); err != nil {
				t.Fatalf("start after a stop made room: %v", err)
			}
			break
		}
	}
}

func TestSetDesired_NeedsEULA(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, nil)
	sv, err := s.CreateServer(ctx, Actor{Name: "kid"}, input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	// The parent withdraws the acceptance.
	set, _ := s.Settings(ctx)
	set.EULAAccepted = false
	if _, err := s.SaveSettings(ctx, Actor{Name: "parent"}, set); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetDesired(ctx, Actor{Name: "kid"}, sv.ID, DesiredRunning); !errors.Is(err, ErrEULA) {
		t.Fatalf("start without the EULA: %v", err)
	}
	if _, err := s.AuditRestart(ctx, Actor{Name: "kid"}, sv.ID); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("restart of a stopped server: %v", err)
	}
}

func TestUpdateServer_KeepsPortAndGrandfathers(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, func(x *Settings) { x.AllowPartialChat, x.MaxMemoryMB = true, 8192 })
	in := input("Modded")
	in.Kind, in.MemoryMB = KindFabric, 8192
	sv, err := s.CreateServer(ctx, Actor{Name: "kid"}, in)
	if err != nil {
		t.Fatal(err)
	}
	// The parent tightens both rules afterwards.
	acceptEULA(t, s, func(x *Settings) { x.AllowPartialChat, x.MaxMemoryMB = false, 4096 })

	// Unchanged type and memory stay valid; other fields change.
	in.MOTD, in.AllowList = "Welcome", []string{"Steve"}
	got, err := s.UpdateServer(ctx, Actor{Name: "kid"}, sv.ID, in)
	if err != nil {
		t.Fatalf("change that keeps the old type and memory: %v", err)
	}
	if got.Port != sv.Port || got.MOTD != "Welcome" || len(got.AllowList) != 1 {
		t.Fatalf("changed server = %+v", got)
	}
	// Raising memory, or moving to another type the rule forbids, is refused.
	up := in
	up.MemoryMB = 6144
	if _, err := s.UpdateServer(ctx, Actor{Name: "kid"}, sv.ID, up); !errors.Is(err, ErrBadMemory) {
		t.Fatalf("memory raise past the new limit: %v", err)
	}
	up = in
	up.Kind = KindVanilla
	if _, err := s.UpdateServer(ctx, Actor{Name: "kid"}, sv.ID, up); !errors.Is(err, ErrKindNotAllowed) {
		t.Fatalf("move to another partial-chat type: %v", err)
	}
	// Moving to Paper is always allowed.
	up = in
	up.Kind, up.MemoryMB = KindPaper, 4096
	if _, err := s.UpdateServer(ctx, Actor{Name: "kid"}, sv.ID, up); err != nil {
		t.Fatalf("move to paper: %v", err)
	}
}

func TestDeleteRestorePurge(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, func(x *Settings) { x.MaxServers = 2 })
	kid, parent := Actor{Name: "kid"}, Actor{Name: "parent"}
	a, _ := s.CreateServer(ctx, kid, input("Survival"))
	if _, err := s.SetDesired(ctx, kid, a.ID, DesiredRunning); err != nil {
		t.Fatal(err)
	}

	del, err := s.DeleteServer(ctx, kid, a.ID)
	if err != nil || !del.Deleted() || del.Desired != DesiredStopped || del.PurgedAt != 0 {
		t.Fatalf("deleted server = %+v, %v", del, err)
	}
	for name, err := range map[string]error{
		"start":  func() error { _, err := s.SetDesired(ctx, kid, a.ID, DesiredRunning); return err }(),
		"change": func() error { _, err := s.UpdateServer(ctx, kid, a.ID, input("Survival")); return err }(),
		"delete": func() error { _, err := s.DeleteServer(ctx, kid, a.ID); return err }(),
	} {
		if !errors.Is(err, ErrServerDeleted) {
			t.Errorf("%s of a deleted server: %v", name, err)
		}
	}
	if live, _ := s.ListServers(ctx, false); len(live) != 0 {
		t.Fatalf("deleted server still listed: %d", len(live))
	}

	// The name and the port are free again.
	b, err := s.CreateServer(ctx, kid, input("Survival"))
	if err != nil || b.Port != a.Port {
		t.Fatalf("reuse of a deleted server's name and port: %+v, %v", b, err)
	}
	// Restore is refused while the name is taken, and gets a new port after.
	if _, err := s.RestoreServer(ctx, parent, a.ID); !errors.Is(err, ErrServerNameTaken) {
		t.Fatalf("restore over a taken name: %v", err)
	}
	if _, err := s.UpdateServer(ctx, kid, b.ID, input("Second")); err != nil {
		t.Fatal(err)
	}
	back, err := s.RestoreServer(ctx, parent, a.ID)
	if err != nil || back.Deleted() || back.Port == b.Port || back.Desired != DesiredStopped {
		t.Fatalf("restored server = %+v, %v", back, err)
	}
	if _, err := s.RestoreServer(ctx, parent, a.ID); !errors.Is(err, ErrNotDeleted) {
		t.Fatalf("restore of a live server: %v", err)
	}
	if err := s.MarkPurged(ctx, parent, a.ID); !errors.Is(err, ErrNotDeleted) {
		t.Fatalf("purge of a live server: %v", err)
	}

	// Restore respects the server limit.
	if _, err := s.DeleteServer(ctx, kid, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateServer(ctx, kid, input("Third")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RestoreServer(ctx, parent, a.ID); !errors.Is(err, ErrServerLimit) {
		t.Fatalf("restore past the limit: %v", err)
	}

	if err := s.MarkPurged(ctx, parent, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPurged(ctx, parent, a.ID); !errors.Is(err, ErrPurged) {
		t.Fatalf("second purge: %v", err)
	}
	if _, err := s.RestoreServer(ctx, parent, a.ID); !errors.Is(err, ErrPurged) {
		t.Fatalf("restore of a purged server: %v", err)
	}
	gone, _ := s.ListServers(ctx, true)
	if len(gone) != 1 || gone[0].PurgedAt == 0 {
		t.Fatalf("deleted list = %+v", gone)
	}
	got := strings.Join(auditActions(t, s), ",")
	for _, want := range []string{"server.delete", "server.restore", "server.purge", "server.start"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit lacks %s: %s", want, got)
		}
	}
}
