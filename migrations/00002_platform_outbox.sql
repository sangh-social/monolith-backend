-- +goose Up
-- Support tables that belong to no module.
CREATE SCHEMA platform;
GRANT USAGE ON SCHEMA platform TO sangh_app;

CREATE TABLE platform.outbox (                     -- each event stored once
  id         uuid CONSTRAINT pk_outbox PRIMARY KEY,
  event      text NOT NULL,                        -- 'post.created', 'proposal.passed', ...
  payload    jsonb NOT NULL,                       -- ids plus a version: {"v":1,"post_id":...}
  request_id text,                                 -- links the worker's logs to the request
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_outbox_created_at ON platform.outbox (created_at);

CREATE TABLE platform.outbox_deliveries (          -- one row per handler, saved with the event
  event_id   uuid NOT NULL CONSTRAINT fk_outbox_deliveries_event REFERENCES platform.outbox (id),
  handler    text NOT NULL,                        -- 'notification.push', 'media.publish', ...
  attempts   smallint NOT NULL DEFAULT 0,
  last_error text,
  done_at    timestamptz,                          -- committed with the handler's own changes
  failed_at  timestamptz,                          -- given up: not retried, needs a person
  CONSTRAINT pk_outbox_deliveries PRIMARY KEY (event_id, handler),
  CONSTRAINT ck_outbox_deliveries_finished CHECK (done_at IS NULL OR failed_at IS NULL)
);
-- The daily sweep resends these.
CREATE INDEX ix_outbox_deliveries_event_id ON platform.outbox_deliveries (event_id)
  WHERE done_at IS NULL AND failed_at IS NULL;

-- No UPDATE on outbox: what happened never changes.
GRANT SELECT, INSERT, DELETE ON platform.outbox TO sangh_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON platform.outbox_deliveries TO sangh_app;

-- +goose Down
DROP TABLE platform.outbox_deliveries, platform.outbox;
DROP SCHEMA platform;
