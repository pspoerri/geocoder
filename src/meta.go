package main

// Source tag: both data files carry a small key/value `meta` table saying
// what they were built from, so a frontend can show how old the data is.
// GET /version returns it per file.

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/paulmach/osm/osmpbf"
)

// version is the release tag, set at image build with -X main.version.
var version = "dev"

// pbfDataTime is the OSM replication timestamp in the file header: the moment
// the data was current. "" when the header has none.
func pbfDataTime(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	s := osmpbf.New(context.Background(), f, 1)
	defer s.Close()
	h, err := s.Header()
	if err != nil || h.ReplicationTimestamp.IsZero() {
		return ""
	}
	return h.ReplicationTimestamp.UTC().Format(time.RFC3339)
}

func writeMeta(db interface {
	Exec(string, ...any) (sql.Result, error)
}, in string) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		return err
	}
	for k, v := range map[string]string{
		"source":         "OpenStreetMap planet (ODbL)",
		"data_timestamp": pbfDataTime(in),
		"built_at":       time.Now().UTC().Format(time.RFC3339),
	} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO meta VALUES(?, ?)`, k, v); err != nil {
			return err
		}
	}
	return nil
}

// fileMeta is one file's entry in /version: its name, its meta table, and the
// file time for files built before the table existed.
func fileMeta(db *sql.DB, path string) map[string]string {
	m := map[string]string{"file": filepath.Base(path)}
	if st, err := os.Stat(path); err == nil {
		m["file_modified"] = st.ModTime().UTC().Format(time.RFC3339)
	}
	rows, err := db.Query(`SELECT key, value FROM meta`)
	if err != nil {
		return m // no meta table
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil && v != "" {
			m[k] = v
		}
	}
	return m
}

func versionHandler(v map[string]map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeJSON(w, v) }
}
