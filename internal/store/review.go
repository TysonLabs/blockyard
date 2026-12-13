package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// Chat review. See migration 0010.

// Severities, lowest first.
var Severities = []string{"none", "low", "medium", "high"}

// SeverityRank orders severities; an unknown one is -1.
func SeverityRank(s string) int {
	for i, v := range Severities {
		if v == s {
			return i
		}
	}
	return -1
}

// FailuresBeforeAlarm is how many failed runs in a row make Blockyard tell
// the parent that chat review is not working.
const FailuresBeforeAlarm = 3

// keepReviews is how many runs are kept.
const keepReviews = 2000

// Refusals of the chat review settings.
var (
	ErrBadReviewURL      = errors.New("the model address must be an http or https address, such as http://127.0.0.1:8080/v1")
	ErrBadReviewModel    = errors.New("type the model's name (1 to 200 characters)")
	ErrBadReviewInterval = errors.New("the time between reviews must be 1 to 1440 minutes")
	ErrBadNtfyURL        = errors.New("the notification server must be an http or https address, such as https://ntfy.sh")
	ErrBadNtfyTopic      = errors.New("the notification topic can hold letters, digits, - and _ (at most 64)")
	ErrBadMinSeverity    = errors.New("choose low, medium or high")
)

var ntfyTopicRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ReviewConfig is the parent's choices for chat review and where the
// worker stands.
type ReviewConfig struct {
	Enabled        bool
	LLMURL         string
	Model          string
	IntervalMin    int
	NtfyURL        string
	NtfyTopic      string // "" = no notifications
	MinSeverity    string
	IncludeSummary bool

	Watermark       int64
	Failures        int
	FailureNotified bool
	CheckedAt       int64
}

func cleanBaseURL(raw string) (string, bool) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 300 || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return raw, true
}

func (c *ReviewConfig) normalize() error {
	var ok bool
	if c.LLMURL, ok = cleanBaseURL(c.LLMURL); !ok {
		return ErrBadReviewURL
	}
	c.Model = strings.TrimSpace(c.Model)
	if len(c.Model) > 200 || strings.ContainsAny(c.Model, "\r\n\x00") || (c.Enabled && c.Model == "") {
		return ErrBadReviewModel
	}
	if c.IntervalMin < 1 || c.IntervalMin > 1440 {
		return ErrBadReviewInterval
	}
	if c.NtfyURL, ok = cleanBaseURL(c.NtfyURL); !ok {
		return ErrBadNtfyURL
	}
	c.NtfyTopic = strings.TrimSpace(c.NtfyTopic)
	if c.NtfyTopic != "" && !ntfyTopicRE.MatchString(c.NtfyTopic) {
		return ErrBadNtfyTopic
	}
	if SeverityRank(c.MinSeverity) < 1 {
		return ErrBadMinSeverity
	}
	return nil
}

func readReviewConfig(ctx context.Context, q querier) (ReviewConfig, error) {
	var c ReviewConfig
	err := q.QueryRowContext(ctx, `SELECT enabled, llm_url, model, interval_min, ntfy_url, ntfy_topic, min_severity, include_summary,
		watermark, failures, failure_notified, checked_at FROM chat_review_config WHERE id = 1`).Scan(
		&c.Enabled, &c.LLMURL, &c.Model, &c.IntervalMin, &c.NtfyURL, &c.NtfyTopic, &c.MinSeverity, &c.IncludeSummary,
		&c.Watermark, &c.Failures, &c.FailureNotified, &c.CheckedAt)
	return c, err
}

// ReviewConfig returns the chat review settings and state.
func (s *Store) ReviewConfig(ctx context.Context) (ReviewConfig, error) {
	return readReviewConfig(ctx, s.db)
}

// SaveReviewConfig stores the parent's choices. Turning the review on
// starts it at the present end of the chat: older chat is not sent. The
// notification topic works like a password, so the audit log says only
// whether one is set.
func (s *Store) SaveReviewConfig(ctx context.Context, actor Actor, in ReviewConfig) (ReviewConfig, error) {
	if err := in.normalize(); err != nil {
		return ReviewConfig{}, err
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		old, err := readReviewConfig(ctx, tx)
		if err != nil {
			return err
		}
		mark := old.Watermark
		failures, told := old.Failures, old.FailureNotified
		if in.Enabled && !old.Enabled {
			if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(id), 0) FROM chat_events").Scan(&mark); err != nil {
				return err
			}
			failures, told = 0, false
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chat_review_config SET enabled = ?, llm_url = ?, model = ?, interval_min = ?, ntfy_url = ?, ntfy_topic = ?,
			min_severity = ?, include_summary = ?, watermark = ?, failures = ?, failure_notified = ? WHERE id = 1`,
			in.Enabled, in.LLMURL, in.Model, in.IntervalMin, in.NtfyURL, in.NtfyTopic, in.MinSeverity, in.IncludeSummary, mark, failures, told); err != nil {
			return err
		}
		onOff := func(b bool) string {
			if b {
				return "on"
			}
			return "off"
		}
		detail := "review " + onOff(in.Enabled) + "; model " + in.Model + " at " + in.LLMURL + "; every " + itoa(int64(in.IntervalMin)) +
			" min; notifications " + onOff(in.NtfyTopic != "") + " from " + in.MinSeverity + "; summary in notification " + onOff(in.IncludeSummary)
		return audit(ctx, tx, s.nowMillis(), actor, "chat.review_settings", "chat review", detail)
	})
	if err != nil {
		return ReviewConfig{}, err
	}
	return s.ReviewConfig(ctx)
}

// ReviewLine is one chat line of a batch.
type ReviewLine struct {
	ID     int64  `json:"id"`
	AtNs   int64  `json:"at_ns"`
	Server string `json:"server"`
	Kind   string `json:"kind"`
	Player string `json:"player"`
	Target string `json:"target,omitempty"`
	Body   string `json:"body"`
}

// ChatForReview returns what players wrote after the event with id after,
// oldest first, at most limit lines: chat, private messages and actions.
func (s *Store) ChatForReview(ctx context.Context, after int64, limit int) ([]ReviewLine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, e.at_ns, sv.name, e.kind, e.player, e.target, e.body
		FROM chat_events e JOIN servers sv ON sv.id = e.server_id
		WHERE e.id > ? AND e.kind IN ('chat','private','action') ORDER BY e.id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewLine
	for rows.Next() {
		var l ReviewLine
		if err := rows.Scan(&l.ID, &l.AtNs, &l.Server, &l.Kind, &l.Player, &l.Target, &l.Body); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// FlaggedLine is a chat line the model pointed out, with its reason.
type FlaggedLine struct {
	ReviewLine
	Reason string `json:"reason"`
}

// Review is one batch that was sent to the model, and its outcome.
type Review struct {
	ID           int64
	StartedAt    int64
	FinishedAt   int64
	Cause        string // timer, manual
	OK           bool
	FirstEventID int64
	LastEventID  int64
	Messages     int
	Model        string
	Severity     string // "" for a failed run
	Summary      string
	Flagged      []FlaggedLine
	Error        string
	Notified     bool
}

// ReviewIdle records that the worker looked and found nothing new.
func (s *Store) ReviewIdle(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE chat_review_config SET checked_at = ? WHERE id = 1", s.nowMillis())
	return err
}

// RecordReview stores a run. A run that is OK moves the position to its
// last line and ends a row of failures. A failed run leaves the position,
// so the same lines are sent again, and counts one failure. It returns
// the state after the run.
func (s *Store) RecordReview(ctx context.Context, r Review) (ReviewConfig, error) {
	flagged, err := json.Marshal(r.Flagged)
	if err != nil {
		return ReviewConfig{}, err
	}
	if r.Flagged == nil {
		flagged = []byte("[]")
	}
	status := "failed"
	if r.OK {
		status = "ok"
	}
	var out ReviewConfig
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO chat_reviews (started_at, finished_at, cause, status, first_event_id, last_event_id, messages, model,
			severity, summary, flagged, error, notified) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.StartedAt, r.FinishedAt, r.Cause, status, r.FirstEventID, r.LastEventID, r.Messages, r.Model,
			r.Severity, oneLine(r.Summary, 600), string(flagged), oneLine(r.Error, 400), r.Notified); err != nil {
			return err
		}
		if r.OK {
			if _, err := tx.ExecContext(ctx, `UPDATE chat_review_config SET watermark = max(watermark, ?), failures = 0, failure_notified = 0, checked_at = ? WHERE id = 1`,
				r.LastEventID, r.FinishedAt); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, "UPDATE chat_review_config SET failures = failures + 1, checked_at = ? WHERE id = 1", r.FinishedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM chat_reviews WHERE id <= (SELECT max(id) FROM chat_reviews) - ?", keepReviews); err != nil {
			return err
		}
		out, err = readReviewConfig(ctx, tx)
		return err
	})
	return out, err
}

// ReviewAlarmSent records that the parent was told about the present row
// of failures, so they are told once.
func (s *Store) ReviewAlarmSent(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE chat_review_config SET failure_notified = 1 WHERE id = 1")
	return err
}

// ListReviews returns the newest runs, newest first.
func (s *Store) ListReviews(ctx context.Context, limit int) ([]*Review, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, started_at, finished_at, cause, status = 'ok', first_event_id, last_event_id, messages, model,
		severity, summary, flagged, error, notified FROM chat_reviews ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Review
	for rows.Next() {
		var r Review
		var flagged string
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.Cause, &r.OK, &r.FirstEventID, &r.LastEventID, &r.Messages, &r.Model,
			&r.Severity, &r.Summary, &flagged, &r.Error, &r.Notified); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(flagged), &r.Flagged); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}
