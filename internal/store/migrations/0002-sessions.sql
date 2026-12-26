-- Browsers hold a session's token, a login's id and secret, and its ticket.
-- Only their hashes are here.
CREATE TABLE sessions (
	hash           text PRIMARY KEY,
	id             text NOT NULL UNIQUE,
	provider       text NOT NULL,
	subject        text NOT NULL,
	identity       jsonb NOT NULL,
	external_id    text NOT NULL,
	created        timestamptz NOT NULL,
	auth_time      timestamptz NOT NULL,
	last_seen      timestamptz NOT NULL,
	expires        timestamptz NOT NULL,
	checked        timestamptz NOT NULL,
	checking_until timestamptz,
	ip             text NOT NULL,
	user_agent     text NOT NULL
);
CREATE INDEX sessions_subject ON sessions (subject);
CREATE INDEX sessions_external ON sessions (provider, external_id) WHERE external_id <> '';

CREATE TABLE people (
	subject       text PRIMARY KEY,
	provider      text NOT NULL,
	identity      jsonb NOT NULL,
	seen          timestamptz NOT NULL,
	checked       timestamptz,
	looking_until timestamptz,
	timezone      text NOT NULL DEFAULT '',
	theme         text NOT NULL DEFAULT ''
);

CREATE TABLE logins (
	id          text PRIMARY KEY,
	provider    text NOT NULL,
	next        text NOT NULL,
	reauth      boolean NOT NULL,
	secret      text NOT NULL,
	ticket      text UNIQUE,
	identity    jsonb,
	external_id text NOT NULL DEFAULT '',
	not_after   timestamptz,
	auth_time   timestamptz,
	expires     timestamptz NOT NULL
);

-- The sessions.json files read in, by hash, so none is read in twice.
CREATE TABLE imports (
	hash text PRIMARY KEY,
	at   timestamptz NOT NULL DEFAULT now()
);
