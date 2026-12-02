-- Copy of the ITFlow clients and tickets the app needs, refreshed by the
-- server at intervals (ITFlow has no webhooks). Only the fields the app uses;
-- no notes, ticket texts or contact details.

CREATE TABLE itflow_clients (
    id           bigint PRIMARY KEY,
    name         text NOT NULL,
    abbreviation text NOT NULL DEFAULT '',
    lead         boolean NOT NULL DEFAULT false,
    archived     boolean NOT NULL DEFAULT false,
    synced_at    timestamptz NOT NULL
);

-- Dates are kept as ITFlow delivers them (its local time, no zone).
CREATE TABLE itflow_tickets (
    id          bigint PRIMARY KEY,
    client_id   bigint,
    number      text NOT NULL,
    subject     text NOT NULL,
    status      bigint NOT NULL,
    status_name text NOT NULL,
    priority    text NOT NULL DEFAULT '',
    billable    boolean NOT NULL DEFAULT false,
    project_id  bigint,
    created_at  text NOT NULL DEFAULT '',
    updated_at  text NOT NULL DEFAULT '',
    resolved_at text NOT NULL DEFAULT '',
    closed_at   text NOT NULL DEFAULT '',
    archived    boolean NOT NULL DEFAULT false,
    synced_at   timestamptz NOT NULL
);

CREATE INDEX itflow_tickets_client_idx ON itflow_tickets (client_id);

-- Time booked on ITFlow tickets. The ID comes from the app, so a repeated
-- request never books twice.
CREATE TABLE itflow_bookings (
    id         uuid PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    ticket_id  bigint NOT NULL,
    seconds    integer NOT NULL CHECK (seconds > 0),
    state      text NOT NULL CHECK (state IN ('pending', 'done', 'failed')),
    reply_id   bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
