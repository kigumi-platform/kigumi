-- The replicas of core that run, and the public half of the key each signs
-- identities with. The private half never leaves the replica's memory.
CREATE TABLE replicas (
	id          text PRIMARY KEY,
	name        text NOT NULL,
	version     text NOT NULL,
	config_hash text NOT NULL,
	key_id      text NOT NULL,
	public_key  bytea NOT NULL,
	started     timestamptz NOT NULL DEFAULT now(),
	seen        timestamptz NOT NULL DEFAULT now(),
	stopped     timestamptz
);
