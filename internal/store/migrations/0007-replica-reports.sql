-- What each replica reports (JSON) of itself and its plugins, for the status over
-- all of them, and since when it has its config.
ALTER TABLE replicas ADD COLUMN report text;
ALTER TABLE replicas ADD COLUMN config_since timestamptz NOT NULL DEFAULT now();
