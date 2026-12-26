-- What each caller can still spend of its rate limit, over all replicas.
-- key is a hash of who it is. Unlogged: after a crash of the server
-- everyone starts with a full bucket.
CREATE UNLOGGED TABLE rate_limits (
	kind   text NOT NULL,
	key    bytea NOT NULL,
	tokens double precision NOT NULL,
	at     timestamptz NOT NULL,
	PRIMARY KEY (kind, key)
);
