package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testHash stands in for an encoded password hash: the store never parses it.
const testHash = "$argon2id$test"

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func mustParent(t *testing.T, s *Store, name string) *User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), Actor{Name: "test"}, NewUser{
		Username: name, DisplayName: name, Role: RoleParent, PasswordHash: testHash,
	})
	if err != nil {
		t.Fatalf("create parent %s: %v", name, err)
	}
	return u
}

func mustManager(t *testing.T, s *Store, name string) *User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), Actor{Name: "test"}, NewUser{
		Username: name, DisplayName: name, Role: RoleManager, PasswordHash: testHash,
	})
	if err != nil {
		t.Fatalf("create manager %s: %v", name, err)
	}
	return u
}

func auditActions(t *testing.T, s *Store) []string {
	t.Helper()
	rows, _, err := s.ListAudit(context.Background(), 0, AuditPageMax)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i].Action+" "+rows[i].Target)
	}
	return out
}

func TestOpen_ReopenKeepsDataAndForeignKeysAreOn(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "with ?odd#name%.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	u := mustParent(t, s, "dana")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	if _, err := s.UserByID(ctx, u.ID); err != nil {
		t.Fatalf("user lost across reopen: %v", err)
	}
	// A session for a missing user must be refused by the foreign key.
	_, err = s.db.ExecContext(ctx, "INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at) VALUES (x'00', 9999, 'c', 1, 1, 2)")
	if err == nil {
		t.Fatal("insert of a session for a missing user succeeded: foreign keys are off")
	}
}

func TestOpen_RefusesNewerSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO schema_migrations (version, name, applied_at) VALUES (9999, 'future', 1)"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(ctx, path); err == nil {
		s.Close()
		t.Fatal("opened a database with a schema newer than this build")
	}
}

func TestCreateUser_NormalisesAndRefuses(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	u, err := s.CreateUser(ctx, Actor{Name: "test"}, NewUser{Username: "  Sam_1 ", DisplayName: " Sam ", Role: RoleManager, PasswordHash: testHash})
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "sam_1" || u.DisplayName != "Sam" {
		t.Fatalf("got %q / %q, want sam_1 / Sam", u.Username, u.DisplayName)
	}
	// Lookup uses the same normalisation as the write.
	if got, err := s.UserByUsername(ctx, "SAM_1"); err != nil || got.ID != u.ID {
		t.Fatalf("lookup by differently-cased name: %v", err)
	}

	cases := []struct {
		name string
		in   NewUser
		want error
	}{
		{"duplicate", NewUser{Username: "SAM_1", DisplayName: "x", Role: RoleManager, PasswordHash: testHash}, ErrUsernameTaken},
		{"short", NewUser{Username: "ab", DisplayName: "x", Role: RoleManager, PasswordHash: testHash}, ErrBadUsername},
		{"space", NewUser{Username: "a b c", DisplayName: "x", Role: RoleManager, PasswordHash: testHash}, ErrBadUsername},
		{"markup", NewUser{Username: "<b>bob</b>", DisplayName: "x", Role: RoleManager, PasswordHash: testHash}, ErrBadUsername},
		{"long", NewUser{Username: strings.Repeat("a", 33), DisplayName: "x", Role: RoleManager, PasswordHash: testHash}, ErrBadUsername},
		{"empty name", NewUser{Username: "okname", DisplayName: "   ", Role: RoleManager, PasswordHash: testHash}, ErrBadDisplayName},
		{"control char", NewUser{Username: "okname", DisplayName: "a\x00b", Role: RoleManager, PasswordHash: testHash}, ErrBadDisplayName},
		{"long name", NewUser{Username: "okname", DisplayName: strings.Repeat("é", 61), Role: RoleManager, PasswordHash: testHash}, ErrBadDisplayName},
		{"role", NewUser{Username: "okname", DisplayName: "x", Role: "admin", PasswordHash: testHash}, ErrBadRole},
	}
	for _, c := range cases {
		if _, err := s.CreateUser(ctx, Actor{Name: "test"}, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	// A 60-rune name of two-byte runes is inside the limit: it counts runes.
	if _, err := s.CreateUser(ctx, Actor{Name: "test"}, NewUser{Username: "okname", DisplayName: strings.Repeat("é", 60), Role: RoleManager, PasswordHash: testHash}); err != nil {
		t.Errorf("60-rune name refused: %v", err)
	}
	if n, _ := s.CountUsers(ctx); n != 2 {
		t.Errorf("refused creates left rows behind: %d users, want 2", n)
	}
}

func TestCreateFirstParent_OnlyOnce(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)

	// Many setup requests at once: exactly one wins.
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = s.CreateFirstParent(ctx, NewUser{Username: "parent" + string(rune('a'+i)), DisplayName: "P", PasswordHash: testHash})
		}()
	}
	close(start)
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrSetupDone):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d setup requests succeeded, want exactly 1", won)
	}
	users, err := s.ListUsers(ctx)
	if err != nil || len(users) != 1 || users[0].Role != RoleParent {
		t.Fatalf("want one parent, got %d users (%v)", len(users), err)
	}
	// The role is forced: a caller cannot make the first account a manager.
	if got := auditActions(t, s); len(got) != 1 || !strings.HasPrefix(got[0], "setup.complete ") {
		t.Fatalf("audit = %v, want one setup.complete", got)
	}
}

func TestSetDisabled_Rules(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	p1 := mustParent(t, s, "parent1")
	kid := mustManager(t, s, "kiddo")
	actor := ActorOf(p1)

	if err := s.SetDisabled(ctx, actor, p1.ID, true); !errors.Is(err, ErrSelf) {
		t.Fatalf("disable self: got %v, want ErrSelf", err)
	}
	// Another actor (the host, or a manager through a bug) still cannot
	// remove the last active parent.
	if err := s.SetDisabled(ctx, Actor{Name: "other"}, p1.ID, true); !errors.Is(err, ErrLastParent) {
		t.Fatalf("disable last parent: got %v, want ErrLastParent", err)
	}
	if err := s.SetDisabled(ctx, actor, 424242, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disable missing: got %v, want ErrNotFound", err)
	}

	tok, _, err := s.CreateSession(ctx, kid.ID, kid.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDisabled(ctx, actor, kid.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session of a disabled account still resolves: %v", err)
	}
	if _, _, err := s.CreateSession(ctx, kid.ID, kid.PasswordHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("created a session for a disabled account: %v", err)
	}
	if err := s.SetDisabled(ctx, actor, kid.ID, false); err != nil {
		t.Fatal(err)
	}
	// Enabling does not bring the old session back.
	if _, _, err := s.SessionUser(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old session came back after enable: %v", err)
	}

	// With a second active parent, the first can be disabled by the second.
	p2 := mustParent(t, s, "parent2")
	if err := s.SetDisabled(ctx, ActorOf(p2), p1.ID, true); err != nil {
		t.Fatalf("disable one of two parents: %v", err)
	}
	// A disabled parent does not count as "another active parent".
	if err := s.SetDisabled(ctx, Actor{Name: "other"}, p2.ID, true); !errors.Is(err, ErrLastParent) {
		t.Fatalf("disable last ACTIVE parent: got %v, want ErrLastParent", err)
	}

	got := strings.Join(auditActions(t, s), "\n")
	for _, want := range []string{"user.disable kiddo", "user.enable kiddo", "user.disable parent1"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "user.disable parent2") {
		t.Errorf("a refused disable was audited as done:\n%s", got)
	}
}

func TestSessions_ExpiryIdleAndTouch(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	c := newClock()
	s.SetClock(c.Now)
	u := mustManager(t, s, "kiddo")

	tok, sess, err := s.CreateSession(ctx, u.ID, u.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) < 40 || len(sess.CSRFToken) < 40 || tok == sess.CSRFToken {
		t.Fatalf("weak or reused tokens: %d / %d chars", len(tok), len(sess.CSRFToken))
	}
	// The cookie value is not stored.
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sessions WHERE cast(token_hash AS TEXT) = ? OR csrf_token = ?", tok, tok).Scan(&n); err != nil || n != 0 {
		t.Fatalf("raw session token found in the database (%d, %v)", n, err)
	}
	if _, _, err := s.SessionUser(ctx, tok+"x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a wrong token resolved: %v", err)
	}
	if _, _, err := s.SessionUser(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an empty token resolved: %v", err)
	}

	// Used every 6 days: stays alive past the idle limit, until the
	// absolute lifetime ends.
	for day := 6; day < 30; day += 6 {
		c.Add(6 * 24 * time.Hour)
		if _, _, err := s.SessionUser(ctx, tok); err != nil {
			t.Fatalf("day %d: an active session ended early: %v", day, err)
		}
	}
	c.Add(6*24*time.Hour + time.Second) // day 30
	if _, _, err := s.SessionUser(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session outlived its absolute lifetime: %v", err)
	}

	// Unused for the idle limit: ends.
	tok2, _, err := s.CreateSession(ctx, u.ID, u.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	c.Add(SessionIdle - time.Second)
	if _, _, err := s.SessionUser(ctx, tok2); err != nil {
		t.Fatalf("session ended before the idle limit: %v", err)
	}
	c.Add(SessionIdle)
	if _, _, err := s.SessionUser(ctx, tok2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("idle session still resolves: %v", err)
	}

	// Prune removes dead rows and keeps live ones.
	live, _, _ := s.CreateSession(ctx, u.ID, u.PasswordHash)
	dead, _, _ := s.CreateSession(ctx, u.ID, u.PasswordHash)
	_ = dead
	if _, err := s.db.ExecContext(ctx, "UPDATE sessions SET last_seen_at = 0 WHERE token_hash = ?", HashToken(dead)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneSessions(ctx); err != nil || n != 1 {
		t.Fatalf("prune removed %d (%v), want 1", n, err)
	}
	if _, _, err := s.SessionUser(ctx, live); err != nil {
		t.Fatalf("prune removed a live session: %v", err)
	}
}

func TestSetPassword_EndsOtherSessions(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	u := mustManager(t, s, "kiddo")
	other := mustManager(t, s, "friend")
	keep, keepSess, _ := s.CreateSession(ctx, u.ID, u.PasswordHash)
	drop, _, _ := s.CreateSession(ctx, u.ID, u.PasswordHash)
	bystander, _, _ := s.CreateSession(ctx, other.ID, other.PasswordHash)

	if err := s.SetPassword(ctx, ActorOf(u), u.ID, "$argon2id$new", keepSess.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, keep); err != nil {
		t.Errorf("the session that changed the password ended: %v", err)
	}
	if _, _, err := s.SessionUser(ctx, drop); !errors.Is(err, ErrNotFound) {
		t.Errorf("another session of the account survived a password change: %v", err)
	}
	if _, _, err := s.SessionUser(ctx, bystander); err != nil {
		t.Errorf("another account's session ended: %v", err)
	}
	got, _ := s.UserByID(ctx, u.ID)
	if got.PasswordHash != "$argon2id$new" {
		t.Errorf("hash not stored")
	}

	// A reset by someone else (nil keep) ends every session.
	if err := s.SetPassword(ctx, Actor{Name: "host command"}, u.ID, "$argon2id$newer", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, keep); !errors.Is(err, ErrNotFound) {
		t.Errorf("a session survived a password reset: %v", err)
	}
	if err := s.SetPassword(ctx, Actor{Name: "x"}, 424242, "$h", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("reset of a missing account: got %v, want ErrNotFound", err)
	}
	if err := s.SetPassword(ctx, Actor{Name: "x"}, u.ID, "", nil); err == nil {
		t.Errorf("an empty hash was stored")
	}
}

func TestCreateSession_RefusesPasswordChangedAfterVerification(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	u := mustManager(t, s, "kiddo")
	verifiedHash := u.PasswordHash

	// This is the login/reset race: the login has verified the old hash, then
	// a parent changes the password before the login inserts its session.
	const newHash = "$argon2id$new"
	if err := s.SetPassword(ctx, Actor{Name: "parent"}, u.ID, newHash, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateSession(ctx, u.ID, verifiedHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session created from a superseded password hash: %v", err)
	}
	if _, _, err := s.CreateSession(ctx, u.ID, newHash); err != nil {
		t.Fatalf("current password hash did not create a session: %v", err)
	}
}

func TestSetPassword_EndedSessionCannotUndoReset(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	u := mustManager(t, s, "kiddo")
	_, sess, err := s.CreateSession(ctx, u.ID, u.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}

	const parentHash = "$argon2id$parent-reset"
	if err := s.SetPassword(ctx, Actor{Name: "parent"}, u.ID, parentHash, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPassword(ctx, ActorOf(u), u.ID, "$argon2id$stale-self-change", sess.TokenHash); !errors.Is(err, ErrNotFound) {
		t.Fatalf("password changed through a session ended by the reset: %v", err)
	}
	got, err := s.UserByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash != parentHash {
		t.Fatalf("stale self-change overwrote the parent's reset: %q", got.PasswordHash)
	}
}

func TestAudit_AppendOnlyAndPaged(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	for i := range 7 {
		if err := s.Audit(ctx, Actor{Name: "test"}, "test.event", string(rune('a'+i)), ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE audit_log SET detail = 'edited'"); err == nil {
		t.Error("an audit row was updated")
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM audit_log"); err == nil {
		t.Error("audit rows were deleted")
	}
	if err := s.Audit(ctx, Actor{}, "test.event", "", ""); err == nil {
		t.Error("an audit row with no actor name was written")
	}

	var seen []string
	before := int64(0)
	pages := 0
	for {
		rows, more, err := s.ListAudit(ctx, before, 3)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			seen = append(seen, r.Target)
		}
		pages++
		if !more {
			break
		}
		before = rows[len(rows)-1].ID
	}
	if got := strings.Join(seen, ""); got != "gfedcba" || pages != 3 {
		t.Fatalf("paged read = %q in %d pages, want gfedcba in 3", got, pages)
	}
}
