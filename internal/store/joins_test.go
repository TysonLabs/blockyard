package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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
	if err != nil || !pj.Fresh || pj.Server.ID != sv.ID || pj.Pack != nil || string(pj.Modpack) != "zip" {
		t.Fatalf("public join = %+v, %v", pj, err)
	}
	for _, bad := range []string{"", "x", strings.Repeat("0", 32), strings.ToUpper(j.PublicID), j.PublicID + "0", "' OR 1=1 --"} {
		if _, err := s.JoinByPublicID(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("public id %q: %v", bad, err)
		}
	}

	// A stale page can retain its stored file, but the public snapshot must
	// not expose it.
	again, err := s.PublishJoin(ctx, ActorOf(kid), sv.ID, JoinDoc{}, []byte("stale zip"), "other mark")
	if err != nil || again.PublicID != j.PublicID || !again.HasModpack {
		t.Fatalf("renewed = %+v, %v", again, err)
	}
	if pj, _ := s.JoinByPublicID(ctx, j.PublicID); pj.Fresh || pj.Modpack != nil {
		t.Fatal("a stale page counts as up to date or exposes its modpack")
	}
	// Renew without a modpack: the same link; the old file is gone.
	again, err = s.PublishJoin(ctx, ActorOf(kid), sv.ID, JoinDoc{}, nil, mark)
	if err != nil || again.PublicID != j.PublicID || again.HasModpack {
		t.Fatalf("renewed without modpack = %+v, %v", again, err)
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
	if n != 4 {
		t.Fatalf("audit rows = %d, want 3 publishes and 1 removal", n)
	}
}

func TestReadTxDoesNotTakeTheWriteLock(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	set := DefaultSettings()

	started := make(chan struct{})
	release := make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		readDone <- s.readTx(ctx, func(q querier) error {
			if _, err := readSettings(ctx, q); err != nil {
				return err
			}
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	writeDone := make(chan error, 1)
	go func() {
		set.AllowJoinPages = true
		_, err := s.SaveSettings(ctx, Actor{Name: "parent"}, set)
		writeDone <- err
	}()
	select {
	case err := <-writeDone:
		if err != nil {
			close(release)
			<-readDone
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		<-readDone
		t.Fatal("a read-only transaction reserved SQLite's write lock")
	}
	close(release)
	if err := <-readDone; err != nil {
		t.Fatal(err)
	}
}
