package server

import (
	"context"
	"net/http"
)

const databasePath = "/_kigumi/database"

// PluginDatabase is where a plugin keeps its records.
type PluginDatabase struct {
	URL            string `json:"url"`
	Migrate        string `json:"migrate"`
	MaxConnections int    `json:"maxConnections,omitempty"`
}

// handleDatabase serves GET /_kigumi/database: the calling plugin's own
// connection to the database, for one that runs elsewhere and so is not
// given it as it starts. It holds a password, so it is only ever the
// caller's, and never cached.
func (s *server) handleDatabase(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, ok := s.callerFromToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	var d *PluginDatabase
	if s.database != nil {
		var err error
		if d, err = s.database(r.Context(), caller.Name); err != nil {
			s.log.Error("cannot say where a plugin keeps its records", "plugin", caller.Name, "error", err)
			writeError(w, http.StatusServiceUnavailable, "database_unavailable", "core's database settings cannot be used; its log says why")
			return
		}
	}
	if d == nil {
		writeError(w, http.StatusNotFound, "no_database", "kigumi.yml has no database setting: keep the records in a SQLite file")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// DatabaseFunc answers where a plugin keeps its records, nil for its own
// SQLite file.
type DatabaseFunc func(ctx context.Context, plugin string) (*PluginDatabase, error)
