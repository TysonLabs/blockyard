package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCreator_ProjectsAndPictures(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	kid := mustUser(t, s, "kiddo", RoleManager)
	for _, bad := range []string{"", "   ", "\n"} {
		if _, err := s.CreateProject(ctx, ActorOf(kid), bad, "", "1.21.4", 46); !errors.Is(err, ErrBadProjectName) {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	if _, err := s.CreateProject(ctx, ActorOf(kid), "x", "", "1.21.4", 0); !errors.Is(err, ErrBadTexture) {
		t.Fatalf("format 0: %v", err)
	}
	p, err := s.CreateProject(ctx, ActorOf(kid), "  My\npack ", "d", "1.21.4", 46)
	if err != nil || p.Name != "My pack" || p.Version != "1.21.4" || p.Format != 46 || p.Painted != 0 || p.CreatedName != "kiddo" {
		t.Fatalf("project = %+v, %v", p, err)
	}
	const stone = "assets/minecraft/textures/block/stone.png"
	for name, bad := range map[string][]byte{"empty": nil, "too large": make([]byte, MaxTextureBytes+1)} {
		if err := s.SaveTexture(ctx, p.ID, stone, bad); !errors.Is(err, ErrBadTexture) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.SaveTexture(ctx, p.ID, "", []byte("x")); !errors.Is(err, ErrBadTexture) {
		t.Fatalf("empty path: %v", err)
	}
	if err := s.SaveTexture(ctx, 99, stone, []byte("x")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no project: %v", err)
	}
	if err := s.SaveTexture(ctx, p.ID, stone, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTexture(ctx, p.ID, stone, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Texture(ctx, p.ID, stone); err != nil || string(got) != "two" {
		t.Fatalf("texture = %q, %v", got, err)
	}
	if _, err := s.Texture(ctx, p.ID, "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unpainted: %v", err)
	}
	if p, _ = s.ProjectByID(ctx, p.ID); p.Painted != 1 {
		t.Fatalf("painted = %d", p.Painted)
	}
	list, _ := s.Painted(ctx, p.ID, false)
	full, _ := s.Painted(ctx, p.ID, true)
	if len(list) != 1 || len(list[0].PNG) != 0 || len(full) != 1 || string(full[0].PNG) != "two" {
		t.Fatalf("painted lists: %+v %+v", list, full)
	}
	if err := s.ResetTexture(ctx, p.ID, stone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Texture(ctx, p.ID, stone); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after reset: %v", err)
	}

	// Delete: the pictures go, and the project is gone for every call.
	s.SaveTexture(ctx, p.ID, stone, []byte("x"))
	if err := s.DeleteProject(ctx, ActorOf(kid), p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProjectByID(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted project: %v", err)
	}
	if _, err := s.Texture(ctx, p.ID, stone); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted project's picture: %v", err)
	}
	if err := s.SaveTexture(ctx, p.ID, stone, []byte("x")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("save into a deleted project: %v", err)
	}
	if err := s.DeleteProject(ctx, ActorOf(kid), p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if list, _ := s.ListProjects(ctx); len(list) != 0 {
		t.Fatalf("list = %d", len(list))
	}
	for i := 0; i < MaxProjects; i++ {
		if _, err := s.CreateProject(ctx, ActorOf(kid), "p", "", "1.21.4", 46); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateProject(ctx, ActorOf(kid), "p", "", "1.21.4", 46); !errors.Is(err, ErrTooManyProjects) {
		t.Fatalf("over the limit: %v", err)
	}
	var actions []string
	rows, _ := s.db.QueryContext(ctx, "SELECT DISTINCT action FROM audit_log WHERE action LIKE 'creator.%' ORDER BY action")
	defer rows.Close()
	for rows.Next() {
		var a string
		rows.Scan(&a)
		actions = append(actions, a)
	}
	if strings.Join(actions, ",") != "creator.create,creator.delete" {
		t.Fatalf("audit actions = %v", actions)
	}
}

func TestCreator_BuildTakesThePlaceOfTheLastBuild(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := mustUser(t, s, "dana", RoleParent)
	kid := mustUser(t, s, "kiddo", RoleManager)
	acceptEULA(t, s, nil)
	sv, err := s.CreateServer(ctx, ActorOf(kid), input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := s.CreateProject(ctx, ActorOf(kid), "Mine", "", "1.21.4", 46)
	if _, _, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(1)); !errors.Is(err, ErrNothingPainted) {
		t.Fatalf("empty build: %v", err)
	}
	s.SaveTexture(ctx, p.ID, "assets/minecraft/textures/block/stone.png", []byte("x"))
	bad := newPack(1)
	bad.SHA1 = "nope"
	if _, _, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, bad); !errors.Is(err, ErrBadPackFile) {
		t.Fatalf("bad file facts: %v", err)
	}
	if _, _, err := s.RecordBuild(ctx, ActorOf(kid), 99, newPack(1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no project: %v", err)
	}

	// A kid's build is in the library at once: no parent is asked.
	first, old, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(1))
	if err != nil || old != "" || first.Status != PackApproved || first.Source != "creator" || first.PublicID == "" {
		t.Fatalf("first build = %+v, old %q, %v", first, old, err)
	}
	if p, _ = s.ProjectByID(ctx, p.ID); p.PackID != first.ID {
		t.Fatalf("project's build = %d", p.PackID)
	}
	if err := s.SetServerPack(ctx, ActorOf(kid), sv.ID, first.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(1)); !errors.Is(err, ErrPackExists) {
		t.Fatalf("the same bytes again: %v", err)
	}

	// The next build: the server follows, the old build leaves the library.
	second, old, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(2))
	if err != nil || old != first.SHA256 || second.ID == first.ID {
		t.Fatalf("second build = %+v, old %q, %v", second, old, err)
	}
	if was, _ := s.PackByID(ctx, first.ID); was.Status != PackRetired {
		t.Fatalf("old build's status = %s", was.Status)
	}
	if sp, _ := s.ServerPack(ctx, sv.ID); sp == nil || sp.Pack.ID != second.ID || !sp.Required {
		t.Fatalf("server's pack = %+v", sp)
	}
	if second.PublicID == first.PublicID {
		t.Fatal("the new build has the old build's public name")
	}

	// A parent took the build out: the next build does not put the old one
	// back, and no server gets the new one by itself.
	if _, err := s.RetirePack(ctx, ActorOf(parent), second.ID); err != nil {
		t.Fatal(err)
	}
	third, old, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(3))
	if err != nil || old != "" || third.Status != PackApproved {
		t.Fatalf("third build = %+v, old %q, %v", third, old, err)
	}
	if sp, _ := s.ServerPack(ctx, sv.ID); sp != nil {
		t.Fatalf("server got a pack by itself: %+v", sp)
	}

	// Deleting the project leaves its build in the library.
	if err := s.DeleteProject(ctx, ActorOf(kid), p.ID); err != nil {
		t.Fatal(err)
	}
	if still, _ := s.PackByID(ctx, third.ID); still.Status != PackApproved {
		t.Fatalf("build after project delete: %s", still.Status)
	}
	var n int
	s.db.QueryRowContext(ctx, "SELECT count(*) FROM audit_log WHERE action = 'creator.build'").Scan(&n)
	if n != 3 {
		t.Fatalf("build audit rows = %d", n)
	}
}

func TestCreator_RetiredBuildDoesNotBypassLibraryLimit(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := mustUser(t, s, "dana", RoleParent)
	kid := mustUser(t, s, "kiddo", RoleManager)
	p, err := s.CreateProject(ctx, ActorOf(kid), "Mine", "", "1.21.4", 46)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTexture(ctx, p.ID, "assets/minecraft/textures/block/stone.png", []byte("x")); err != nil {
		t.Fatal(err)
	}
	first, _, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(500))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetirePack(ctx, ActorOf(parent), first.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxPacks; i++ {
		if _, err := s.ImportPack(ctx, ActorOf(parent), newPack(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.RecordBuild(ctx, ActorOf(kid), p.ID, newPack(501)); !errors.Is(err, ErrPackLibraryFull) {
		t.Fatalf("build past the library limit: %v", err)
	}
}
