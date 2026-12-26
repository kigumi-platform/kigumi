-- What a person had every replica of core do: reload kigumi.yml, or restart a
-- plugin. One is under way at a time: finished is null and expires ahead.
CREATE TABLE commands (
	id       text PRIMARY KEY,
	kind     text NOT NULL,
	plugin   text NOT NULL,
	asked_by text NOT NULL,
	asked_on text NOT NULL,
	created  timestamptz NOT NULL DEFAULT now(),
	expires  timestamptz NOT NULL,
	finished timestamptz
);

-- One row for each replica that was asked. state is asked, taken, answered or
-- dropped, when the replica that asked no longer waits.
CREATE TABLE command_replicas (
	command text NOT NULL REFERENCES commands ON DELETE CASCADE,
	replica    text NOT NULL,
	state   text NOT NULL,
	answer  jsonb,
	PRIMARY KEY (command, replica)
);
CREATE INDEX command_replicas_asked ON command_replicas (replica) WHERE state = 'asked';
