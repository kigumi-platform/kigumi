-- The legal holds, released ones too: every replica's audit log keeps what
-- the active ones cover.
CREATE TABLE legal_holds (
	id      text PRIMARY KEY,
	created timestamptz NOT NULL,
	hold    jsonb NOT NULL
);
