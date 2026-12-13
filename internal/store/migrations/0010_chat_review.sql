-- Chat review: every few minutes Blockyard sends the new chat lines to a
-- language model that a parent chose (on the host or the home network) and
-- stores what the model says about them.

-- The parent's choices and the worker's position. One row.
CREATE TABLE chat_review_config (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  enabled          INTEGER NOT NULL DEFAULT 0,
  llm_url          TEXT NOT NULL DEFAULT 'http://127.0.0.1:8080/v1',
  model            TEXT NOT NULL DEFAULT '',
  interval_min     INTEGER NOT NULL DEFAULT 5 CHECK (interval_min BETWEEN 1 AND 1440),
  ntfy_url         TEXT NOT NULL DEFAULT 'https://ntfy.sh',
  ntfy_topic       TEXT NOT NULL DEFAULT '',
  min_severity     TEXT NOT NULL DEFAULT 'medium' CHECK (min_severity IN ('low','medium','high')),
  include_summary  INTEGER NOT NULL DEFAULT 0,
  -- The id of the last chat event that was reviewed.
  watermark        INTEGER NOT NULL DEFAULT 0,
  -- Failed runs in a row, and whether the parent was told about them.
  failures         INTEGER NOT NULL DEFAULT 0,
  failure_notified INTEGER NOT NULL DEFAULT 0,
  -- The last time the worker looked, also when there was nothing new.
  checked_at       INTEGER NOT NULL DEFAULT 0
) STRICT;

INSERT INTO chat_review_config (id) VALUES (1);

-- One batch that was sent to the model.
CREATE TABLE chat_reviews (
  id             INTEGER PRIMARY KEY,
  started_at     INTEGER NOT NULL,
  finished_at    INTEGER NOT NULL,
  cause          TEXT NOT NULL CHECK (cause IN ('timer','manual')),
  status         TEXT NOT NULL CHECK (status IN ('ok','failed')),
  first_event_id INTEGER NOT NULL,
  last_event_id  INTEGER NOT NULL,
  messages       INTEGER NOT NULL,
  model          TEXT NOT NULL,
  severity       TEXT NOT NULL CHECK (severity IN ('','none','low','medium','high')),
  summary        TEXT NOT NULL,
  flagged        TEXT NOT NULL,          -- JSON list of the lines the model pointed out
  error          TEXT NOT NULL,          -- why the run failed, or ''
  notified       INTEGER NOT NULL        -- 1 = a notification was sent for this run
) STRICT;

CREATE INDEX chat_reviews_newest ON chat_reviews(id DESC);
