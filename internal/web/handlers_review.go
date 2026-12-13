package web

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/TysonLabs/blockyard/internal/store"
)

// Reviewer is the chat review worker, as the pages use it.
type Reviewer interface {
	// Trigger asks for a review now and does not wait for it.
	Trigger()
	// TestNotify sends a test notification.
	TestNotify(ctx context.Context) error
	// TestModel asks the model about a sample line and returns its severity.
	TestModel(ctx context.Context) (string, error)
}

type reviewView struct {
	Cfg       store.ReviewConfig
	LoadError bool
	// Last is the newest batch, or nil.
	Last *store.Review
	Runs []*store.Review
	// Broken: the review has failed FailuresBeforeAlarm times in a row.
	Broken     bool
	AlarmAfter int
	// NextAt is when the next look is due, unix milliseconds; 0 when off.
	NextAt     int64
	Severities []string
	// Available is false when this build runs no review worker.
	Available bool
}

const reviewRunsShown = 50

func (s *Server) renderReview(w http.ResponseWriter, r *http.Request, status int, errText string, form *store.ReviewConfig) {
	ctx := r.Context()
	view := reviewView{AlarmAfter: store.FailuresBeforeAlarm, Severities: store.Severities[1:], Available: s.cfg.Review != nil}
	cfg, err := s.store.ReviewConfig(ctx)
	runs, err2 := s.store.ListReviews(ctx, reviewRunsShown)
	if err != nil || err2 != nil {
		s.log.Error("chat review read failed", "config_error", err, "runs_error", err2)
		view.LoadError = true
		cfg.MinSeverity, cfg.IntervalMin = "low", 5
	}
	view.Runs = runs
	if len(runs) > 0 {
		view.Last = runs[0]
	}
	view.Broken = cfg.Enabled && cfg.Failures >= store.FailuresBeforeAlarm
	if cfg.Enabled && cfg.CheckedAt > 0 {
		view.NextAt = cfg.CheckedAt + int64(cfg.IntervalMin)*60_000
	}
	if form != nil {
		// Show again what the parent typed, with the stored state.
		form.Watermark, form.Failures, form.FailureNotified, form.CheckedAt = cfg.Watermark, cfg.Failures, cfg.FailureNotified, cfg.CheckedAt
		cfg = *form
	}
	view.Cfg = cfg
	s.render(w, r, status, "app", "review", pageData{Title: "Chat review", ActiveNav: "review", Error: errText, Data: view})
}

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	s.renderReview(w, r, http.StatusOK, "", nil)
}

func (s *Server) handleReviewSave(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	interval, err := strconv.Atoi(r.PostFormValue("interval_min"))
	if err != nil {
		interval = 0 // refused below, with the sentence for it
	}
	in := store.ReviewConfig{
		Enabled:        r.PostFormValue("enabled") == "1",
		LLMURL:         r.PostFormValue("llm_url"),
		Model:          r.PostFormValue("model"),
		IntervalMin:    interval,
		NtfyURL:        r.PostFormValue("ntfy_url"),
		NtfyTopic:      r.PostFormValue("ntfy_topic"),
		MinSeverity:    r.PostFormValue("min_severity"),
		IncludeSummary: r.PostFormValue("include_summary") == "1",
	}
	_, err = s.store.SaveReviewConfig(r.Context(), store.ActorOf(st.user), in)
	switch {
	case isRefusal(err):
		s.renderReview(w, r, http.StatusUnprocessableEntity, sentence(err), &in)
		return
	case err != nil:
		s.log.Error("chat review settings save failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, msgSaveFail)
		return
	}
	s.setFlash(w, "review_saved")
	http.Redirect(w, r, "/chat/review", http.StatusSeeOther)
}

func (s *Server) handleReviewRun(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Review == nil {
		s.renderError(w, r, http.StatusNotFound, "Chat review is not available.")
		return
	}
	cfg, err := s.store.ReviewConfig(r.Context())
	if err != nil {
		s.log.Error("chat review read failed", "error", err)
		s.renderError(w, r, http.StatusInternalServerError, "The review could not be started. Try again.")
		return
	}
	if !cfg.Enabled {
		s.renderReview(w, r, http.StatusUnprocessableEntity, "Turn chat review on first.", nil)
		return
	}
	s.cfg.Review.Trigger()
	s.setFlash(w, "review_started")
	http.Redirect(w, r, "/chat/review", http.StatusSeeOther)
}

// reviewTestTimeout keeps a test inside the portal's own answer time.
const reviewTestTimeout = 45 * time.Second

func (s *Server) handleReviewTest(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Review == nil {
		s.renderError(w, r, http.StatusNotFound, "Chat review is not available.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), reviewTestTimeout)
	defer cancel()
	var err error
	flash := "review_notify_ok"
	switch r.PostFormValue("what") {
	case "notify":
		err = s.cfg.Review.TestNotify(ctx)
	case "model":
		flash = "review_model_ok"
		_, err = s.cfg.Review.TestModel(ctx)
	default:
		s.renderError(w, r, http.StatusBadRequest, "That test is not known.")
		return
	}
	if err != nil {
		// The reason is the worker's own sentence (an address that did
		// not answer, a status code): it helps the parent fix the setting.
		s.log.Warn("chat review test failed", "what", r.PostFormValue("what"), "error", err)
		s.renderReview(w, r, http.StatusBadGateway, "The test failed: "+clipText(err.Error(), 300)+". Save your settings before you test them.", nil)
		return
	}
	s.setFlash(w, flash)
	http.Redirect(w, r, "/chat/review", http.StatusSeeOther)
}

func clipText(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
