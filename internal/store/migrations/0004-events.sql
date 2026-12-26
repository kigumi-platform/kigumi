-- The window of events every replica hands out, in one order: rv has no gaps,
-- so a replica sees when it missed some. Unlogged: after a crash of the server
-- both tables are empty, a new epoch starts and watchers list again.
CREATE UNLOGGED TABLE event_log (
	rv     bigint PRIMARY KEY,
	at     timestamptz NOT NULL,
	record text NOT NULL -- JSON
);
CREATE INDEX event_log_at ON event_log (at);

-- One row. Whoever adds events holds it until they commit, so they are
-- numbered in the order they appear.
CREATE UNLOGGED TABLE event_head (
	one   boolean PRIMARY KEY DEFAULT true CHECK (one),
	epoch text NOT NULL,
	home  oid NOT NULL,    -- of this table: a restored copy starts a new epoch
	head  bigint NOT NULL, -- the latest event
	gone  bigint NOT NULL  -- the latest one that left the window
);
