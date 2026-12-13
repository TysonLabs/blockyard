package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func newPack(n int) NewPack {
	hex := itoa(int64(1000 + n))
	return NewPack{Name: "Pack " + hex, Description: "d", Format: 46, SHA1: strings.Repeat("a", 36) + hex, SHA256: strings.Repeat("b", 60) + hex,
		Size: 1234, Files: 3, MaxBytes: 1 << 20}
}

func TestPacks_KidImportWaitsParentImportIsApproved(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := mustUser(t, s, "dana", RoleParent)
	kid := mustUser(t, s, "kiddo", RoleManager)

	p, err := s.ImportPack(ctx, ActorOf(kid), newPack(1))
	if err != nil || p.Status != PackPending || p.DecidedAt != 0 || p.CreatedName != "kiddo" {
		t.Fatalf("kid import = %+v, %v", p, err)
	}
	// The same file again, by anybody, is refused while it is live.
	if _, err := s.ImportPack(ctx, ActorOf(parent), newPack(1)); !errors.Is(err, ErrPackExists) {
		t.Fatalf("same file: %v", err)
	}
	q, err := s.ImportPack(ctx, ActorOf(parent), newPack(2))
	if err != nil || q.Status != PackApproved || q.DecidedName != "dana" || q.DecidedAt == 0 {
		t.Fatalf("parent import = %+v, %v", q, err)
	}
	// The role is the one in the database, not one the caller claims.
	if p3, err := s.ImportPack(ctx, Actor{ID: kid.ID, Name: "dana"}, newPack(3)); err != nil || p3.Status != PackPending {
		t.Fatalf("a kid who names a parent: %+v, %v", p3, err)
	}
	if _, err := s.ImportPack(ctx, Actor{ID: 999, Name: "ghost"}, newPack(4)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}

	if _, err := s.ApprovePack(ctx, ActorOf(parent), p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApprovePack(ctx, ActorOf(parent), p.ID); !errors.Is(err, ErrPackNotPending) {
		t.Fatalf("approve twice: %v", err)
	}
	if _, err := s.DeclinePack(ctx, ActorOf(parent), p.ID); !errors.Is(err, ErrPackNotPending) {
		t.Fatalf("decline an approved pack: %v", err)
	}
	lib, _ := s.ListPacks(ctx, PackApproved)
	if len(lib) != 2 {
		t.Fatalf("library = %d packs", len(lib))
	}
	if used, _ := s.PackFileInUse(ctx, p.SHA256); !used {
		t.Fatal("an approved pack's file is not in use")
	}
	if got, err := s.RetirePack(ctx, ActorOf(parent), p.ID); err != nil || got.Status != PackRetired {
		t.Fatalf("retire = %+v, %v", got, err)
	}
	if used, _ := s.PackFileInUse(ctx, p.SHA256); used {
		t.Fatal("a retired pack's file is still in use")
	}
	// A retired file can come in again.
	if _, err := s.ImportPack(ctx, ActorOf(kid), newPack(1)); err != nil {
		t.Fatalf("import after retire: %v", err)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 50)
	seen := map[string]int{}
	for _, r := range rows {
		seen[r.Action]++
	}
	if seen["pack.import"] != 4 || seen["pack.approve"] != 1 || seen["pack.retire"] != 1 {
		t.Fatalf("audit = %v", seen)
	}
}

func TestPacks_LimitsAndBadInput(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	kid := mustUser(t, s, "kiddo", RoleManager)
	for i := 0; i < MaxPendingPacks; i++ {
		if _, err := s.ImportPack(ctx, ActorOf(kid), newPack(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ImportPack(ctx, ActorOf(kid), newPack(99)); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("over the waiting limit: %v", err)
	}
	for name, change := range map[string]func(*NewPack){
		"no name":    func(p *NewPack) { p.Name = " \n " },
		"bad sha1":   func(p *NewPack) { p.SHA1 = strings.ToUpper(p.SHA1) },
		"bad sha256": func(p *NewPack) { p.SHA256 = "../" + p.SHA256[3:] },
		"too large":  func(p *NewPack) { p.Size = p.MaxBytes + 1 },
		"no files":   func(p *NewPack) { p.Files = 0 },
		"empty":      func(p *NewPack) { p.Size = 0 },
	} {
		in := newPack(200)
		change(&in)
		if _, err := s.ImportPack(ctx, ActorOf(kid), in); !errors.Is(err, ErrBadPackName) && !errors.Is(err, ErrBadPackFile) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := newPack(201)
	long.Name = strings.Repeat("n", 200) + "\nsecond line"
	long.SHA256 = strings.Repeat("c", 64)
	long.SHA1 = strings.Repeat("c", 40)
	// The waiting list is full, so this is refused for that reason, after
	// its name was cut: a long name is not an error.
	if _, err := s.ImportPack(ctx, ActorOf(kid), long); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("long name: %v", err)
	}
}

func mustUser(t *testing.T, s *Store, name string, role Role) *User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), Actor{Name: "test"}, NewUser{Username: name, DisplayName: name, Role: role, PasswordHash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestServerPack_LinkAndLines(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := mustUser(t, s, "dana", RoleParent)
	kid := mustUser(t, s, "kiddo", RoleManager)
	set := acceptEULA(t, s, nil)
	sv, err := s.CreateServer(ctx, ActorOf(kid), input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := s.ImportPack(ctx, ActorOf(kid), newPack(1))
	lib, _ := s.ImportPack(ctx, ActorOf(parent), newPack(2))
	if len(lib.PublicID) != 32 || lib.PublicID == waiting.PublicID {
		t.Fatalf("public ids: %q %q", lib.PublicID, waiting.PublicID)
	}
	// Only a library pack can go on a server.
	if err := s.SetServerPack(ctx, ActorOf(kid), sv.ID, waiting.ID, false); !errors.Is(err, ErrPackNotInLibrary) {
		t.Fatalf("a waiting pack on a server: %v", err)
	}
	if err := s.SetServerPack(ctx, ActorOf(kid), sv.ID, 999, false); !errors.Is(err, ErrPackNotInLibrary) {
		t.Fatalf("an unknown pack on a server: %v", err)
	}
	if err := s.SetServerPack(ctx, ActorOf(kid), sv.ID, lib.ID, true); err != nil {
		t.Fatal(err)
	}
	sp, err := s.ServerPack(ctx, sv.ID)
	if err != nil || sp == nil || sp.Pack.ID != lib.ID || !sp.Required {
		t.Fatalf("server pack = %+v, %v", sp, err)
	}
	// No address or no file port: no link, and the typed fields stay shut.
	if PackLinkFor(set, sp) != nil {
		t.Fatal("a link without an address and a file port")
	}
	lines := strings.Join(PropertyLines(ServerProps{}, set, PackLinkFor(set, sp)), "\n")
	if !strings.Contains(lines, "\nresource-pack=\n") {
		t.Fatalf("lines without a link: %s", lines)
	}
	set.PublicHost, set.FilesPort = "play.example.net", 8123
	if set, err = s.SaveSettings(ctx, ActorOf(parent), set); err != nil {
		t.Fatal(err)
	}
	link := PackLinkFor(set, sp)
	want := "http://play.example.net:8123/p/" + lib.PublicID + ".zip"
	if link == nil || link.URL != want || link.SHA1 != lib.SHA1 || !link.Required {
		t.Fatalf("link = %+v", link)
	}
	// The library pack is sent with the parent's switch for typed links
	// off, and it wins over a typed link when the switch is on.
	typed := ServerProps{Known: map[string]string{"resource-pack": "https://example.org/other.zip", "require-resource-pack": "false"}}
	for _, open := range []bool{false, true} {
		set.AllowResourcePacks = open
		lines = "\n" + strings.Join(PropertyLines(typed, set, link), "\n") + "\n"
		for _, l := range []string{"resource-pack=" + want, "resource-pack-sha1=" + lib.SHA1, "require-resource-pack=true"} {
			if !strings.Contains(lines, "\n"+l+"\n") {
				t.Errorf("switch %v: no line %q", open, l)
			}
		}
		if strings.Contains(lines, "example.org") {
			t.Errorf("switch %v: the typed link was sent too", open)
		}
	}
	if got, err := s.PackByPublicID(ctx, lib.PublicID); err != nil || got.ID != lib.ID {
		t.Fatalf("by public id: %v", err)
	}
	for _, id := range []string{waiting.PublicID, "", "../x", strings.ToUpper(lib.PublicID), lib.PublicID + "0"} {
		if _, err := s.PackByPublicID(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("public id %q: %v", id, err)
		}
	}
	// Taking the pack out takes it off the server and off the listener.
	if _, err := s.RetirePack(ctx, ActorOf(parent), lib.ID); err != nil {
		t.Fatal(err)
	}
	if sp, err := s.ServerPack(ctx, sv.ID); err != nil || sp != nil {
		t.Fatalf("server pack after retire = %+v, %v", sp, err)
	}
	if _, err := s.PackByPublicID(ctx, lib.PublicID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a retired pack is still public: %v", err)
	}
	rows, _, _ := s.ListAudit(ctx, 0, 50)
	found := false
	for _, r := range rows {
		found = found || (r.Action == "server.pack" && strings.Contains(r.Detail, "none -> #2") && strings.Contains(r.Detail, "(required)"))
	}
	if !found {
		t.Fatal("the pack choice is not in the audit log")
	}
}

func TestSettings_FilesPort(t *testing.T) {
	s := openTest(t)
	set := acceptEULA(t, s, nil)
	for port, ok := range map[int]bool{0: true, 8123: true, 65535: true, 80: false, 1023: false, 65536: false, -1: false,
		set.PortFirst: false, set.PortFirst + set.PortCount - 1: false, set.PortFirst + set.PortCount: true} {
		next := set
		next.FilesPort = port
		_, err := s.SaveSettings(context.Background(), Actor{Name: "dana"}, next)
		if ok != (err == nil) || (!ok && !errors.Is(err, ErrBadFilesPort)) {
			t.Errorf("file port %d: %v", port, err)
		}
	}
}
