package review

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/TysonLabs/blockyard/internal/store"
)

// Classifier is the model. *Model is the real one.
type Classifier interface {
	Classify(ctx context.Context, baseURL, model string, lines []store.ReviewLine) (Verdict, error)
}

// Notifier tells the parent. *Ntfy is the real one.
type Notifier interface {
	Send(ctx context.Context, serverURL, topic, title, text string, priority int, tag string) error
}

// Worker runs the review.
type Worker struct {
	st     *store.Store
	model  Classifier
	notify Notifier
	log    *slog.Logger
	now    func() time.Time

	// one run at a time, whoever asks
	mu   sync.Mutex
	kick chan struct{}
}

// New returns a worker. Run starts it.
func New(st *store.Store, model Classifier, notify Notifier, log *slog.Logger) *Worker {
	return &Worker{st: st, model: model, notify: notify, log: log, now: time.Now, kick: make(chan struct{}, 1)}
}

// Trigger asks for a run now. It does not wait for it.
func (w *Worker) Trigger() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run reviews chat until ctx ends: when a run is due by the parent's
// interval, and when Trigger asks.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		cause := "timer"
		select {
		case <-ctx.Done():
			return
		case <-w.kick:
			cause = "manual"
		case <-t.C:
			cfg, err := w.st.ReviewConfig(ctx)
			if err != nil {
				if ctx.Err() == nil {
					w.log.Error("chat review settings read failed", "error", err)
				}
				continue
			}
			if !cfg.Enabled || w.now().UnixMilli()-cfg.CheckedAt < int64(cfg.IntervalMin)*60_000 {
				continue
			}
		}
		if err := w.RunOnce(ctx, cause); err != nil && ctx.Err() == nil {
			w.log.Error("chat review run failed", "error", err)
		}
	}
}

// RunOnce reviews the chat lines that are new since the last good run. The
// error it returns is a fault of Blockyard's own storage; a model or a
// notification that fails is recorded as a failed run instead.
func (w *Worker) RunOnce(ctx context.Context, cause string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	cfg, err := w.st.ReviewConfig(ctx)
	if err != nil {
		return err
	}
	if !cfg.Enabled {
		return nil
	}
	lines, err := w.st.ChatForReview(ctx, cfg.Watermark, MaxLines)
	if err != nil {
		return err
	}
	if len(lines) == 0 {
		return w.st.ReviewIdle(ctx)
	}
	// What does not fit in one question waits for the next run.
	_, used := Transcript(lines)
	lines = lines[:used]

	run := store.Review{StartedAt: w.now().UnixMilli(), Cause: cause, Model: cfg.Model,
		FirstEventID: lines[0].ID, LastEventID: lines[len(lines)-1].ID, Messages: len(lines)}
	verdict, err := w.model.Classify(ctx, cfg.LLMURL, cfg.Model, lines)
	// The model answers, but not in a usable form. If the same lines were
	// sent again and again, one line could stop the review for good, and
	// whoever writes chat could do that on purpose. So the batch is halved
	// until the model answers. A single line that still gets no usable
	// answer is shown to the parent as a finding of its own.
	for errors.Is(err, ErrBadAnswer) && ctx.Err() == nil {
		if len(lines) == 1 {
			verdict, err = unjudged(lines[0]), nil
			break
		}
		lines = lines[:(len(lines)+1)/2]
		run.LastEventID, run.Messages = lines[len(lines)-1].ID, len(lines)
		verdict, err = w.model.Classify(ctx, cfg.LLMURL, cfg.Model, lines)
	}
	if err == nil {
		run.Severity, run.Summary, run.Flagged = verdict.Severity, verdict.Summary, verdict.Flagged
		// The parent is told before the run counts as done. If telling
		// fails, the run fails and the same lines are reviewed again, so a
		// finding is never stored without the parent hearing of it.
		if cfg.NtfyTopic != "" && store.SeverityRank(verdict.Severity) >= store.SeverityRank(cfg.MinSeverity) {
			title, text, priority := alertText(cfg, verdict, len(lines))
			if err = w.notify.Send(ctx, cfg.NtfyURL, cfg.NtfyTopic, title, text, priority, "warning"); err == nil {
				run.Notified = true
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err() // Blockyard is stopping: not a failure of the review
	}
	run.OK = err == nil
	if err != nil {
		run.Error = err.Error()
		run.Severity, run.Summary, run.Flagged = "", "", nil
		w.log.Warn("chat review failed", "error", err, "messages", len(lines))
	}
	run.FinishedAt = w.now().UnixMilli()
	after, err := w.st.RecordReview(ctx, run)
	if err != nil {
		return err
	}
	// Three failures in a row: tell the parent, once, that the review
	// itself is not working.
	if !run.OK && after.Failures >= store.FailuresBeforeAlarm && !after.FailureNotified && after.NtfyTopic != "" {
		text := "Chat review failed " + strconv.Itoa(after.Failures) + " times in a row. New chat is not being reviewed. Last error: " + run.Error + ". Open Chat review in the portal."
		if err := w.notify.Send(ctx, after.NtfyURL, after.NtfyTopic, "Blockyard: chat review is not working", text, 4, "rotating_light"); err != nil {
			w.log.Error("chat review alarm could not be sent", "error", err)
		} else if err := w.st.ReviewAlarmSent(ctx); err != nil {
			return err
		}
	}
	return nil
}

// unjudged is the verdict for one line that the model cannot answer about.
func unjudged(l store.ReviewLine) Verdict {
	l.Body = clip(l.Body, maxLineChars)
	return Verdict{
		Severity: "medium",
		Summary:  "The model gave no usable answer about this line. Read it yourself. If this happens often, test the model.",
		Flagged:  []store.FlaggedLine{{ReviewLine: l, Reason: "the model could not judge this line"}},
	}
}

// alertText is the notification for a finding. The model's words go out
// only when the parent chose that: a notification leaves the house.
func alertText(cfg store.ReviewConfig, v Verdict, lines int) (title, text string, priority int) {
	priority = map[string]int{"low": 3, "medium": 4, "high": 5}[v.Severity]
	title = "Blockyard chat: " + v.Severity
	text = strconv.Itoa(len(v.Flagged)) + " of " + strconv.Itoa(lines) + " new chat lines need a look. Open Chat review in the portal."
	if len(v.Flagged) == 0 {
		text = "The model rated " + strconv.Itoa(lines) + " new chat lines as " + v.Severity + " and pointed out no single line. Open Chat review in the portal."
	}
	if cfg.IncludeSummary && v.Summary != "" {
		text = v.Summary + "\n" + text
	}
	return title, text, priority
}

// TestNotify sends a test notification with the stored settings.
func (w *Worker) TestNotify(ctx context.Context) error {
	cfg, err := w.st.ReviewConfig(ctx)
	if err != nil {
		return err
	}
	if cfg.NtfyTopic == "" {
		return errors.New("no notification topic is set")
	}
	return w.notify.Send(ctx, cfg.NtfyURL, cfg.NtfyTopic, "Blockyard: test", "Notifications from Blockyard's chat review reach you.", 3, "white_check_mark")
}

// TestModel asks the model about one harmless sample line with the stored
// settings, so a parent can see that the model answers in the right form.
// It returns the severity the model gave.
func (w *Worker) TestModel(ctx context.Context) (string, error) {
	cfg, err := w.st.ReviewConfig(ctx)
	if err != nil {
		return "", err
	}
	if cfg.Model == "" {
		return "", errors.New("no model name is set")
	}
	v, err := w.model.Classify(ctx, cfg.LLMURL, cfg.Model, []store.ReviewLine{
		{ID: 1, Server: "Test", Kind: "chat", Player: "Player1", Body: "want to build a house together?"},
	})
	return v.Severity, err
}
