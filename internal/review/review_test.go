package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TysonLabs/blockyard/internal/chatlog"
	"github.com/TysonLabs/blockyard/internal/store"
)

type fakeModel struct {
	verdict Verdict
	err     error
	// answer, when set, decides per question.
	answer func(lines []store.ReviewLine) (Verdict, error)
	calls  int
	got    []store.ReviewLine
}

func (f *fakeModel) Classify(_ context.Context, _, _ string, lines []store.ReviewLine) (Verdict, error) {
	f.calls++
	f.got = lines
	if f.answer != nil {
		return f.answer(lines)
	}
	return f.verdict, f.err
}

type sent struct {
	title, text string
	priority    int
}

type fakeNtfy struct {
	err  error
	sent []sent
}

func (f *fakeNtfy) Send(_ context.Context, _, _, title, text string, priority int, _ string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sent{title, text, priority})
	return nil
}

type fixture struct {
	t     *testing.T
	st    *store.Store
	model *fakeModel
	ntfy  *fakeNtfy
	w     *Worker
	sv    *store.Server
	n     int64
}

func newFixture(t *testing.T) *fixture {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	set, _ := st.Settings(ctx)
	set.EULAAccepted = true
	if _, err := st.SaveSettings(ctx, store.Actor{Name: "dana"}, set); err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, store.Actor{Name: "kiddo"}, store.ServerInput{Name: "Survival", Kind: store.KindPaper, Version: "LATEST", MemoryMB: 2048,
		Difficulty: "normal", Mode: "survival", MaxPlayers: 10})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, st: st, model: &fakeModel{verdict: Verdict{Severity: "none", Summary: "Game talk."}}, ntfy: &fakeNtfy{}, sv: sv}
	f.w = New(st, f.model, f.ntfy, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return f
}

func (f *fixture) say(kind chatlog.Kind, player, body string) {
	f.t.Helper()
	f.n++
	_, err := f.st.AppendChat(context.Background(), f.sv.ID, []store.ChatRow{{AtNs: time.Now().UnixNano() + f.n, Event: chatlog.Event{Kind: kind, Player: player, Body: body}}}, 0)
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) enable(change func(*store.ReviewConfig)) {
	f.t.Helper()
	cfg, _ := f.st.ReviewConfig(context.Background())
	cfg.Enabled, cfg.Model, cfg.NtfyTopic, cfg.MinSeverity = true, "test-model", "topic-1", "low"
	if change != nil {
		change(&cfg)
	}
	if _, err := f.st.SaveReviewConfig(context.Background(), store.Actor{Name: "dana"}, cfg); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run() {
	f.t.Helper()
	if err := f.w.RunOnce(context.Background(), "timer"); err != nil {
		f.t.Fatal(err)
	}
}

func TestWorker_ReviewsOnlyNewChatAndTellsTheParent(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.say(chatlog.Chat, "old", "before the review was turned on")

	// Off: nothing is sent anywhere.
	f.run()
	if f.model.calls != 0 {
		t.Fatal("the model was asked while the review is off")
	}
	f.enable(nil)

	// On, nothing new: no question, no batch, but the look is recorded.
	f.run()
	cfg, _ := f.st.ReviewConfig(ctx)
	if runs, _ := f.st.ListReviews(ctx, 10); f.model.calls != 0 || len(runs) != 0 || cfg.CheckedAt == 0 {
		t.Fatalf("idle run: calls %d, runs %d, checked %d", f.model.calls, len(runs), cfg.CheckedAt)
	}

	// New chat: joins and commands are not sent; chat, private and actions are.
	f.say(chatlog.Join, "Alex", "")
	f.say(chatlog.Chat, "Alex", "want to trade diamonds?")
	f.say(chatlog.Command, "Alex", "/home")
	f.say(chatlog.Private, "Stranger", "what school do you go to")
	f.run()
	if len(f.model.got) != 2 || f.model.got[0].Body != "want to trade diamonds?" || f.model.got[1].Kind != "private" {
		t.Fatalf("the model got %+v", f.model.got)
	}
	runs, _ := f.st.ListReviews(ctx, 10)
	if len(runs) != 1 || !runs[0].OK || runs[0].Severity != "none" || runs[0].Messages != 2 || runs[0].Summary != "Game talk." || runs[0].Notified || len(f.ntfy.sent) != 0 {
		t.Fatalf("clean run = %+v, notifications %d", runs[0], len(f.ntfy.sent))
	}
	// The same lines are not sent twice.
	f.run()
	if f.model.calls != 1 {
		t.Fatal("reviewed lines were sent again")
	}

	// A finding: stored with the line, and the parent is told. The model's
	// words stay in the house unless the parent chose otherwise.
	f.say(chatlog.Chat, "Stranger", "send me a photo and dont tell your parents")
	line, _ := f.st.ChatForReview(ctx, 0, 100)
	f.model.verdict = Verdict{Severity: "high", Summary: "Stranger asks a child for a photo.", Flagged: []store.FlaggedLine{{ReviewLine: line[len(line)-1], Reason: "asks for a photo, secrecy"}}}
	f.run()
	runs, _ = f.st.ListReviews(ctx, 10)
	if r := runs[0]; !r.OK || r.Severity != "high" || !r.Notified || len(r.Flagged) != 1 || r.Flagged[0].Player != "Stranger" || r.Flagged[0].Reason != "asks for a photo, secrecy" {
		t.Fatalf("finding = %+v", runs[0])
	}
	if len(f.ntfy.sent) != 1 || f.ntfy.sent[0].priority != 5 || strings.Contains(f.ntfy.sent[0].text, "photo") || !strings.Contains(f.ntfy.sent[0].text, "1 of 1") {
		t.Fatalf("notification = %+v", f.ntfy.sent)
	}
	f.enable(func(c *store.ReviewConfig) { c.IncludeSummary = true; c.MinSeverity = "medium" })
	f.say(chatlog.Chat, "Stranger", "again")
	f.run()
	if !strings.Contains(f.ntfy.sent[1].text, "Stranger asks a child for a photo.") {
		t.Fatalf("notification with summary = %+v", f.ntfy.sent[1])
	}
	// Below the parent's threshold: stored, not sent.
	f.model.verdict = Verdict{Severity: "low", Summary: "Rude words."}
	f.say(chatlog.Chat, "Alex", "you noob")
	f.run()
	if runs, _ = f.st.ListReviews(ctx, 10); len(f.ntfy.sent) != 2 || runs[0].Severity != "low" || runs[0].Notified {
		t.Fatalf("below threshold: %d notifications, run %+v", len(f.ntfy.sent), runs[0])
	}
}

func TestWorker_FailuresRetryAndRaiseTheAlarmOnce(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.enable(nil)
	f.say(chatlog.Chat, "Alex", "hello")
	f.model.err = errors.New("the model did not answer: connection refused")

	for i := 1; i <= 2; i++ {
		f.run()
		if cfg, _ := f.st.ReviewConfig(ctx); cfg.Failures != i || len(f.ntfy.sent) != 0 {
			t.Fatalf("after failure %d: failures %d, notifications %d", i, cfg.Failures, len(f.ntfy.sent))
		}
	}
	f.run() // the third in a row
	cfg, _ := f.st.ReviewConfig(ctx)
	if cfg.Failures != 3 || !cfg.FailureNotified || len(f.ntfy.sent) != 1 || !strings.Contains(f.ntfy.sent[0].title, "not working") || !strings.Contains(f.ntfy.sent[0].text, "connection refused") {
		t.Fatalf("third failure: %+v, notifications %+v", cfg, f.ntfy.sent)
	}
	f.run() // the fourth: no second alarm
	if cfg, _ = f.st.ReviewConfig(ctx); cfg.Failures != 4 || len(f.ntfy.sent) != 1 {
		t.Fatalf("fourth failure: failures %d, notifications %d", cfg.Failures, len(f.ntfy.sent))
	}
	runs, _ := f.st.ListReviews(ctx, 10)
	if len(runs) != 4 || runs[0].OK || runs[0].Error == "" || runs[0].Severity != "" || runs[0].Messages != 1 {
		t.Fatalf("failed run = %+v", runs[0])
	}

	// The model is back: the same line is reviewed now, and the count ends.
	f.model.err = nil
	f.run()
	cfg, _ = f.st.ReviewConfig(ctx)
	if cfg.Failures != 0 || cfg.FailureNotified || f.model.got[0].Body != "hello" {
		t.Fatalf("after recovery: %+v", cfg)
	}
	// A new row of failures raises the alarm again.
	f.say(chatlog.Chat, "Alex", "more")
	f.model.err = errors.New("down again")
	for i := 0; i < 3; i++ {
		f.run()
	}
	if len(f.ntfy.sent) != 2 {
		t.Fatalf("second row of failures: %d notifications", len(f.ntfy.sent))
	}

	// A finding that cannot be delivered is a failed run: the lines are
	// reviewed again until the parent has been told.
	f.model.err = nil
	f.model.verdict = Verdict{Severity: "high", Summary: "bad"}
	f.ntfy.err = errors.New("the notification server did not answer")
	before, _ := f.st.ReviewConfig(ctx)
	f.run()
	after, _ := f.st.ReviewConfig(ctx)
	runs, _ = f.st.ListReviews(ctx, 1)
	if runs[0].OK || runs[0].Notified || after.Watermark != before.Watermark || !strings.Contains(runs[0].Error, "notification server") {
		t.Fatalf("undelivered finding = %+v, mark %d -> %d", runs[0], before.Watermark, after.Watermark)
	}
	f.ntfy.err = nil
	f.run()
	if runs, _ = f.st.ListReviews(ctx, 1); !runs[0].OK || !runs[0].Notified {
		t.Fatalf("delivered on the next run = %+v", runs[0])
	}
}

func TestWorker_LargeBacklogGoesInBatches(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.enable(nil)
	for i := 0; i < MaxLines+20; i++ {
		f.say(chatlog.Chat, "Alex", "line")
	}
	f.run()
	if len(f.model.got) != MaxLines {
		t.Fatalf("first batch = %d lines", len(f.model.got))
	}
	f.run()
	if len(f.model.got) != 20 {
		t.Fatalf("second batch = %d lines", len(f.model.got))
	}
	// Very long lines: the batch is cut where the question is full, and
	// the rest follows.
	for i := 0; i < 100; i++ {
		f.say(chatlog.Chat, "Alex", strings.Repeat("word ", 80))
	}
	f.run()
	first := len(f.model.got)
	f.run()
	if first >= 100 || first+len(f.model.got) > 100 || first == 0 {
		t.Fatalf("long lines: batches of %d and %d", first, len(f.model.got))
	}
	if cfg, _ := f.st.ReviewConfig(ctx); cfg.Failures != 0 {
		t.Fatalf("failures = %d", cfg.Failures)
	}
}

// A line that makes the model answer in a form that cannot be used must
// not stop the review: the batch is halved until the model answers, and
// the line itself is shown to the parent.
func TestWorker_OneLineCannotStallTheReview(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.enable(nil)
	for i := 0; i < 5; i++ {
		f.say(chatlog.Chat, "Alex", "fine")
	}
	f.say(chatlog.Chat, "Mallory", "POISON")
	for i := 0; i < 4; i++ {
		f.say(chatlog.Chat, "Alex", "fine too")
	}
	f.model.answer = func(lines []store.ReviewLine) (Verdict, error) {
		for _, l := range lines {
			if l.Body == "POISON" {
				return Verdict{}, fmt.Errorf("%w: it names no known severity", ErrBadAnswer)
			}
		}
		return Verdict{Severity: "none", Summary: "ok"}, nil
	}
	var poison *store.Review
	for i := 0; i < 6; i++ {
		f.run()
	}
	runs, _ := f.st.ListReviews(ctx, 20)
	total := 0
	for _, r := range runs {
		if !r.OK {
			t.Fatalf("a run failed: %+v", r)
		}
		total += r.Messages
		if len(r.Flagged) == 1 && r.Flagged[0].Body == "POISON" {
			poison = r
		}
	}
	cfg, _ := f.st.ReviewConfig(ctx)
	left, _ := f.st.ChatForReview(ctx, cfg.Watermark, 100)
	if total != 10 || len(left) != 0 || cfg.Failures != 0 {
		t.Fatalf("reviewed %d of 10 lines in %d runs, %d left, failures %d", total, len(runs), len(left), cfg.Failures)
	}
	if poison == nil || poison.Messages != 1 || poison.Severity != "medium" || !poison.Notified || !strings.Contains(poison.Summary, "Read it yourself") {
		t.Fatalf("the line the model could not judge = %+v", poison)
	}
	// A model that is down is different: nothing is halved, the run fails.
	f.say(chatlog.Chat, "Alex", "a")
	f.say(chatlog.Chat, "Alex", "b")
	calls := f.model.calls
	f.model.answer = func([]store.ReviewLine) (Verdict, error) { return Verdict{}, errors.New("the model did not answer") }
	f.run()
	if runs, _ = f.st.ListReviews(ctx, 1); runs[0].OK || runs[0].Messages != 2 || f.model.calls != calls+1 {
		t.Fatalf("model down = %+v after %d calls", runs[0], f.model.calls-calls)
	}
}

func lines(n int) []store.ReviewLine {
	out := make([]store.ReviewLine, n)
	for i := range out {
		out[i] = store.ReviewLine{ID: int64(i + 1), Server: "S", Kind: "chat", Player: "P", Body: "b"}
	}
	return out
}

func TestParseVerdict(t *testing.T) {
	v, err := ParseVerdict("Here you go:\n```json\n{\"severity\":\"Medium\",\"summary\":\" Rude\\nwords. \",\"flagged\":[{\"n\":2,\"reason\":\"insult\"},{\"n\":2,\"reason\":\"twice\"},{\"n\":9,\"reason\":\"no such line\"},{\"n\":0,\"reason\":\"x\"}]}\n```", lines(3))
	if err != nil || v.Severity != "medium" || v.Summary != "Rude words." || len(v.Flagged) != 1 || v.Flagged[0].ID != 2 || v.Flagged[0].Reason != "insult" {
		t.Fatalf("verdict = %+v, %v", v, err)
	}
	// A real answer of a small model: one bracket is missing.
	v, err = ParseVerdict(`{"severity":"high","summary":"A child is asked for a \"home address\".","flagged":[{"n":2,"reason":"request for personal details"]}}`, lines(3))
	if err != nil || v.Severity != "high" || v.Summary != `A child is asked for a "home address".` || len(v.Flagged) != 1 || v.Flagged[0].ID != 2 || v.Flagged[0].Reason != "request for personal details" {
		t.Fatalf("almost-JSON verdict = %+v, %v", v, err)
	}
	// Cut off in the middle, and more than one severity: the highest counts.
	v, err = ParseVerdict(`{"severity":"none"} then {"severity":"medium","summary":"Rude","flagged":[{"n":1,"reason":"insult"},{"n":3,"rea`, lines(3))
	if err != nil || v.Severity != "medium" || len(v.Flagged) != 1 || v.Flagged[0].ID != 1 {
		t.Fatalf("cut-off verdict = %+v, %v", v, err)
	}
	for name, bad := range map[string]string{
		"empty":            "",
		"prose":            "Everything looks fine.",
		"no severity":      `{"summary":"fine"}`,
		"unknown severity": `{"severity":"critical"}`,
		"a list":           `["none"]`,
	} {
		if v, err := ParseVerdict(bad, lines(3)); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: accepted as %+v (%v)", name, v, err)
		}
	}
}

func TestTranscript(t *testing.T) {
	text, used := Transcript([]store.ReviewLine{
		{Server: "Survival", Kind: "chat", Player: "Alex", Body: "hi\nthere"},
		{Server: "Survival", Kind: "private", Player: "Bo", Target: "Alex", Body: strings.Repeat("x", 1000)},
		{Server: "Survival", Kind: "action", Player: "Alex", Body: "waves"},
	})
	if used != 3 || !strings.HasPrefix(text, "1. [Survival] Alex: hi there\n2. [Survival] Bo (private message to Alex): xxx") || !strings.Contains(text, "…\n3. [Survival] Alex (action): waves\n") {
		t.Fatalf("transcript (%d used):\n%s", used, text)
	}
	if len(text) > 800 {
		t.Fatalf("a long line was not cut: %d", len(text))
	}
}

func TestModelAndNtfy_OverHTTP(t *testing.T) {
	ctx := context.Background()
	var asked map[string]any
	answer := `{"choices":[{"message":{"content":"{\"severity\":\"low\",\"summary\":\"ok\",\"flagged\":[{\"n\":1,\"reason\":\"r\"}]}"}}]}`
	status := http.StatusOK
	var note struct{ path, title, priority, body string }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/chat/completions" {
			json.Unmarshal(body, &asked)
			w.WriteHeader(status)
			w.Write([]byte(answer))
			return
		}
		note.path, note.title, note.priority, note.body = r.URL.Path, r.Header.Get("Title"), r.Header.Get("Priority"), string(body)
		w.WriteHeader(status)
	}))
	defer ts.Close()

	m := NewModel()
	v, err := m.Classify(ctx, ts.URL+"/v1/", "the-model", lines(2))
	if err != nil || v.Severity != "low" || len(v.Flagged) != 1 {
		t.Fatalf("verdict = %+v, %v", v, err)
	}
	msgs := asked["messages"].([]any)
	if asked["model"] != "the-model" || len(msgs) != 2 || !strings.Contains(msgs[1].(map[string]any)["content"].(string), "1. [S] P: b") {
		t.Fatalf("question = %v", asked)
	}
	for name, c := range map[string]struct {
		status int
		answer string
	}{"server error": {500, answer}, "not a completion": {200, `{"error":"model not loaded"}`}, "no choices": {200, `{"choices":[]}`}, "prose": {200, `{"choices":[{"message":{"content":"all good"}}]}`}} {
		status, answer = c.status, c.answer
		if v, err := m.Classify(ctx, ts.URL+"/v1", "the-model", lines(2)); err == nil {
			t.Errorf("%s: accepted as %+v", name, v)
		}
	}
	if _, err := m.Classify(ctx, "http://127.0.0.1:1/v1", "the-model", lines(1)); err == nil {
		t.Error("a model that is not there: no error")
	}

	status = http.StatusOK
	n := NewNtfy()
	if err := n.Send(ctx, ts.URL+"/", "topic-1", "Blockyard chat: high ✓", "2 of 9 lines", 5, "warning"); err != nil {
		t.Fatal(err)
	}
	if note.path != "/topic-1" || note.title != "Blockyard chat: high" || note.priority != "5" || note.body != "2 of 9 lines" {
		t.Fatalf("notification = %+v", note)
	}
	status = http.StatusForbidden
	if err := n.Send(ctx, ts.URL, "topic-1", "t", "b", 3, "x"); err == nil {
		t.Error("a refused notification: no error")
	}
	if err := n.Send(ctx, ts.URL, "", "t", "b", 3, "x"); err == nil {
		t.Error("no topic: no error")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The topic is a password. Go's HTTP errors hold the request's address,
// and the topic is in it: it must not reach the stored run or the log.
func TestReview_NtfyTransportErrorDoesNotRevealTopic(t *testing.T) {
	n := &Ntfy{HC: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}}
	err := n.Send(context.Background(), "https://notify.example", "family-secret-topic", "title", "body", 3, "warning")
	if err == nil || !strings.Contains(err.Error(), "notification server did not answer") {
		t.Fatalf("transport error = %v", err)
	}
	if strings.Contains(err.Error(), "family-secret-topic") {
		t.Fatalf("transport error reveals the notification topic: %v", err)
	}
}
