package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/TysonLabs/blockyard/internal/store"
)

type fakeReviewer struct {
	triggers  int
	notifyErr error
	modelErr  error
}

func (f *fakeReviewer) Trigger()                                  { f.triggers++ }
func (f *fakeReviewer) TestNotify(context.Context) error          { return f.notifyErr }
func (f *fakeReviewer) TestModel(context.Context) (string, error) { return "none", f.modelErr }

func TestChatReviewPage(t *testing.T) {
	ctx := context.Background()
	e := newEnvWithFamily(t)
	kid, parent := e.signedIn("kiddo", kidPW), e.signedIn("dana", parentPW)

	// A manager cannot see or change any of it.
	if r := kid.get("/chat/review"); r.status != http.StatusForbidden {
		t.Fatalf("manager GET = %d", r.status)
	}
	for _, p := range []string{"/chat/review", "/chat/review/run", "/chat/review/test"} {
		if r := kid.postForm(p, url.Values{"enabled": {"1"}, "what": {"notify"}}); r.status != http.StatusForbidden {
			t.Fatalf("manager POST %s = %d", p, r.status)
		}
	}
	if r := kid.get("/"); strings.Contains(r.body, `href="/chat/review"`) {
		t.Fatal("a manager sees the Chat review link")
	}

	r := parent.get("/chat/review")
	if r.status != http.StatusOK || !strings.Contains(r.body, "No batch was sent yet.") || !strings.Contains(r.body, ">Off<") {
		t.Fatalf("empty page = %d", r.status)
	}

	// Refusals keep what was typed.
	form := url.Values{"enabled": {"1"}, "llm_url": {"http://127.0.0.1:8080/v1"}, "model": {""}, "interval_min": {"5"},
		"ntfy_url": {"https://ntfy.sh"}, "ntfy_topic": {"family-topic-1"}, "min_severity": {"low"}}
	if r := parent.postForm("/chat/review", form); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "Type the model") || !strings.Contains(r.body, "family-topic-1") {
		t.Fatalf("no model = %d", r.status)
	}
	for field, bad := range map[string]string{"llm_url": "ftp://x", "interval_min": "0", "ntfy_url": "ntfy.sh", "ntfy_topic": "a b/c", "min_severity": "none"} {
		f := url.Values{}
		for k, v := range form {
			f[k] = v
		}
		f.Set("model", "m")
		f.Set(field, bad)
		if r := parent.postForm("/chat/review", f); r.status != http.StatusUnprocessableEntity {
			t.Fatalf("bad %s = %d", field, r.status)
		}
	}
	// "Review now" while off is refused.
	if r := parent.postForm("/chat/review/run", nil); r.status != http.StatusUnprocessableEntity || e.review.triggers != 0 {
		t.Fatalf("run while off = %d, triggers %d", r.status, e.review.triggers)
	}

	form.Set("model", "test-model")
	if r := parent.postForm("/chat/review", form); r.status != http.StatusSeeOther {
		t.Fatalf("save = %d", r.status)
	}
	if r := parent.get("/chat/review"); !strings.Contains(r.body, "Chat review settings saved.") || !strings.Contains(r.body, ">On<") {
		t.Fatal("no confirmation after the save")
	}
	cfg, _ := e.store.ReviewConfig(ctx)
	if !cfg.Enabled || cfg.Model != "test-model" || cfg.NtfyTopic != "family-topic-1" || cfg.IntervalMin != 5 {
		t.Fatalf("stored = %+v", cfg)
	}
	// The audit log says that the settings changed, without the topic.
	if log := e.audit(); !strings.Contains(log, "chat.review_settings") || strings.Contains(log, "family-topic-1") || !strings.Contains(log, "test-model") {
		t.Fatalf("audit = %s", log)
	}

	if r := parent.postForm("/chat/review/run", nil); r.status != http.StatusSeeOther || e.review.triggers != 1 {
		t.Fatalf("run = %d, triggers %d", r.status, e.review.triggers)
	}
	if r := parent.postForm("/chat/review/test", url.Values{"what": {"notify"}}); r.status != http.StatusSeeOther {
		t.Fatalf("notify test = %d", r.status)
	}
	e.review.modelErr = errors.New("the model server answered with status 500")
	if r := parent.postForm("/chat/review/test", url.Values{"what": {"model"}}); r.status != http.StatusBadGateway || !strings.Contains(r.body, "status 500") {
		t.Fatalf("failing model test = %d", r.status)
	}
	if r := parent.postForm("/chat/review/test", url.Values{"what": {"other"}}); r.status != http.StatusBadRequest {
		t.Fatalf("unknown test = %d", r.status)
	}

	// A finding and then three failures, as the worker records them.
	line := store.ReviewLine{ID: 7, AtNs: 1_700_000_000_000_000_000, Server: "Survival", Kind: "chat", Player: "Stranger", Body: "<b>send a photo</b>"}
	if _, err := e.store.RecordReview(ctx, store.Review{StartedAt: 1, FinishedAt: 2, Cause: "timer", OK: true, FirstEventID: 7, LastEventID: 7, Messages: 1, Model: "test-model",
		Severity: "high", Summary: "A stranger asks for a photo.", Flagged: []store.FlaggedLine{{ReviewLine: line, Reason: "asks for a photo"}}, Notified: true}); err != nil {
		t.Fatal(err)
	}
	r = parent.get("/chat/review")
	for _, want := range []string{"A stranger asks for a photo.", "asks for a photo", "&lt;b&gt;send a photo&lt;/b&gt;", ">high<", "you were notified", ">Success<"} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("finding page lacks %q", want)
		}
	}
	if strings.Contains(r.body, "Chat review is not working") || strings.Contains(parent.get("/").body, "Chat review is not working") {
		t.Fatal("alarm shown while the review works")
	}
	for i := 0; i < store.FailuresBeforeAlarm; i++ {
		if _, err := e.store.RecordReview(ctx, store.Review{StartedAt: 3, FinishedAt: 4, Cause: "timer", FirstEventID: 8, LastEventID: 9, Messages: 2, Model: "test-model",
			Error: "the model did not answer: connection refused"}); err != nil {
			t.Fatal(err)
		}
	}
	r = parent.get("/chat/review")
	for _, want := range []string{"Chat review is not working", "connection refused", ">Failed<", ">Not working<"} {
		if !strings.Contains(r.body, want) {
			t.Fatalf("failure page lacks %q", want)
		}
	}
	if !strings.Contains(parent.get("/").body, "Chat review is not working") {
		t.Fatal("the home page does not tell the parent")
	}
	if strings.Contains(kid.get("/").body, "Chat review is not working") {
		t.Fatal("the home page tells a manager")
	}
}
