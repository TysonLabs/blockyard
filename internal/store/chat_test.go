package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/TysonLabs/blockyard/internal/chatlog"
)

func TestChat_AppendOnceAndCursorForward(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	acceptEULA(t, s, nil)
	sv, err := s.CreateServer(ctx, Actor{Name: "kiddo"}, input("Survival"))
	if err != nil {
		t.Fatal(err)
	}
	row := ChatRow{AtNs: 100, Event: chatlog.Event{Kind: chatlog.Chat, Player: "Steve", Body: "hi"}}
	if n, err := s.AppendChat(ctx, sv.ID, []ChatRow{row}, 100); err != nil || n != 1 {
		t.Fatalf("first append: %d, %v", n, err)
	}
	// The same stretch of log read again stores nothing new, and an older
	// position does not move the cursor back.
	if n, err := s.AppendChat(ctx, sv.ID, []ChatRow{row}, 50); err != nil || n != 0 {
		t.Fatalf("second append: %d, %v", n, err)
	}
	if c, err := s.ChatCursor(ctx, sv.ID); err != nil || c != 100 {
		t.Fatalf("cursor = %d, %v; want 100", c, err)
	}
	if c, err := s.ChatCursor(ctx, 9999); err != nil || c != 0 {
		t.Fatalf("cursor of an unread server = %d, %v", c, err)
	}
	if _, err := s.AppendChat(ctx, sv.ID, []ChatRow{{AtNs: 1, Event: chatlog.Event{Kind: "bogus"}}}, 100); err == nil {
		t.Fatal("an unknown kind was stored")
	}
	// Nobody can change or remove an archived event.
	for _, q := range []string{"UPDATE chat_events SET body = 'x'", "DELETE FROM chat_events"} {
		if _, err := s.db.ExecContext(ctx, q); err == nil {
			t.Errorf("%q succeeded on the archive", q)
		}
	}
}

func TestWatchWords(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := Actor{Name: "parent"}
	for _, bad := range []string{"", "a", "<script>", "50%", "this watch word is much longer than forty characters"} {
		if err := s.AddWatchWord(ctx, parent, bad); !errors.Is(err, ErrBadWatchWord) {
			t.Errorf("AddWatchWord(%q) = %v, want ErrBadWatchWord", bad, err)
		}
	}
	for _, w := range []string{"address", "  phone   number ", "ADDRESS"} {
		if err := s.AddWatchWord(ctx, parent, w); err != nil {
			t.Fatalf("AddWatchWord(%q): %v", w, err)
		}
	}
	got, err := s.WatchWords(ctx)
	if err != nil || len(got) != 2 || got[0] != "address" || got[1] != "phone number" {
		t.Fatalf("WatchWords = %v, %v", got, err)
	}
	if err := s.RemoveWatchWord(ctx, parent, "Address"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveWatchWord(ctx, parent, "not there"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.WatchWords(ctx); len(got) != 1 {
		t.Fatalf("after remove: %v", got)
	}
	rows, _, err := s.ListAudit(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Action == "chat.word_add" || r.Action == "chat.word_remove" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("audit rows for watch words = %d, want 3 (two adds, one remove)", n)
	}
}

func TestWatchWords_DuplicateAtLimitIsNoOp(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	parent := Actor{Name: "parent"}
	for i := 0; i < maxWatchWords; i++ {
		if err := s.AddWatchWord(ctx, parent, fmt.Sprintf("word %03d", i)); err != nil {
			t.Fatalf("fill word %d: %v", i, err)
		}
	}
	if err := s.AddWatchWord(ctx, parent, "WORD 000"); err != nil {
		t.Fatalf("duplicate in a full list = %v, want no-op", err)
	}
	if err := s.AddWatchWord(ctx, parent, "one more"); !errors.Is(err, ErrTooManyWatchWords) {
		t.Fatalf("new word in a full list = %v, want ErrTooManyWatchWords", err)
	}
}
