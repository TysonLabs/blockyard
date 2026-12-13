package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestJoin_PublishRenewRemove(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	kid := mustUser(t, s, "kiddo", RoleManager)
	set := acceptEULA(t, s, nil)
	sv, err := s.CreateServer(ctx, ActorOf(kid), input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	mark := JoinMark(sv, nil)
	doc := JoinDoc{Mods: []JoinMod{{Title: "A", Version: "1", Slug: "a"}}, Loader: "0.20.1"}

	if _, err := s.PublishJoin(ctx, ActorOf(kid), sv.ID, doc, []byte("zip"), mark); !errors.Is(err, ErrJoinPagesOff) {
		t.Fatalf("without the switch: %v", err)
	}
	set.AllowJoinPages = true
	if _, err := s.SaveSettings(ctx, Actor{Name: "dana"}, set); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		pack []byte
		mark string
	}{"no mark": {nil, ""}, "huge modpack": {make([]byte, 1<<20+1), mark}} {
		if _, err := s.PublishJoin(ctx, ActorOf(kid), sv.ID, doc, c.pack, c.mark); !errors.Is(err, ErrBadJoin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.PublishJoin(ctx, ActorOf(kid), 99, doc, nil, mark); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no server: %v", err)
	}
	if j, err := s.JoinByServer(ctx, sv.ID); j != nil || err != nil {
		t.Fatalf("before publishing: %+v, %v", j, err)
	}

	j, err := s.PublishJoin(ctx, ActorOf(kid), sv.ID, doc, []byte("zip"), mark)
	if err != nil || len(j.PublicID) != 32 || !j.HasModpack || j.Doc.Mods[0].Title != "A" || j.PublishedName != "kiddo" {
		t.Fatalf("join = %+v, %v", j, err)
	}
	pj, err := s.JoinByPublicID(ctx, j.PublicID)
	if err != nil || !pj.Fresh || pj.Server.ID != sv.ID || pj.Pack != nil {
		t.Fatalf("public join = %+v, %v", pj, err)
	}
	if data, err := s.JoinModpack(ctx, j.PublicID); err != nil || string(data) != "zip" {
		t.Fatalf("modpack = %q, %v", data, err)
	}
	for _, bad := range []string{"", "x", strings.Repeat("0", 32), strings.ToUpper(j.PublicID), j.PublicID + "0", "' OR 1=1 --"} {
		if _, err := s.JoinByPublicID(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("public id %q: %v", bad, err)
		}
	}

	// Renew without a modpack: the same link; the old file is gone.
	again, err := s.PublishJoin(ctx, ActorOf(kid), sv.ID, JoinDoc{}, nil, "other mark")
	if err != nil || again.PublicID != j.PublicID || again.HasModpack {
		t.Fatalf("renewed = %+v, %v", again, err)
	}
	if _, err := s.JoinModpack(ctx, j.PublicID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("modpack after renewing without one: %v", err)
	}
	if pj, _ := s.JoinByPublicID(ctx, j.PublicID); pj.Fresh {
		t.Fatal("a page with another mark counts as up to date")
	}

	// The switch off: the page is not there, and comes back with the switch.
	set.AllowJoinPages = false
	s.SaveSettings(ctx, Actor{Name: "dana"}, set)
	if _, err := s.JoinByPublicID(ctx, j.PublicID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("with the switch off: %v", err)
	}
	set.AllowJoinPages = true
	s.SaveSettings(ctx, Actor{Name: "dana"}, set)

	if err := s.UnpublishJoin(ctx, ActorOf(kid), sv.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UnpublishJoin(ctx, ActorOf(kid), sv.ID); err != nil {
		t.Fatalf("remove twice: %v", err)
	}
	if _, err := s.JoinByPublicID(ctx, j.PublicID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed page: %v", err)
	}
	var n int
	s.db.QueryRowContext(ctx, "SELECT count(*) FROM audit_log WHERE action IN ('server.join_page', 'server.join_page_off')").Scan(&n)
	if n != 3 {
		t.Fatalf("audit rows = %d, want 2 publishes and 1 removal", n)
	}
}
