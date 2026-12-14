CREATE TABLE IF NOT EXISTS saga_state (
 saga_id uuid PRIMARY KEY,
 image_id text NOT NULL,
 user_id text NOT NULL,
 storage_key text NOT NULL,
 status text NOT NULL,
 reason text,
 version integer NOT NULL DEFAULT 0,
 deadline_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS outbox (
 id uuid PRIMARY KEY,
 saga_id uuid NOT NULL,
 routing_key text NOT NULL,
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'PENDING',
 attempts integer NOT NULL DEFAULT 0,
 next_attempt_at timestamptz NOT NULL DEFAULT now(),
 created_at timestamptz NOT NULL DEFAULT now(),
 published_at timestamptz
);

CREATE TABLE IF NOT EXISTS inbox (
 message_id text PRIMARY KEY,
 received_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS saga_status_deadline_idx ON saga_state(status, deadline_at);
CREATE INDEX IF NOT EXISTS outbox_ready_idx ON outbox(status, next_attempt_at);
