package main

import (
	"database/sql"
	"strings"

	_ "modernc.org/sqlite"
)

func OpenIndex(path string) (*sql.DB, error) {
	return sql.Open("sqlite", path)
}

func CreateSchema(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS features(
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  type       TEXT NOT NULL,
  lat        REAL NOT NULL,
  lon        REAL NOT NULL,
  importance REAL NOT NULL,
  country    TEXT,
  locality   TEXT
);
CREATE VIRTUAL TABLE IF NOT EXISTS features_fts USING fts5(
  name, locality, country,
  content='features', content_rowid='id',
  tokenize="unicode61 remove_diacritics 2"
);`)
	return err
}

func InsertFeatures(db *sql.DB, feats []Feature) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO features(name,type,lat,lon,importance,country,locality) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, f := range feats {
		if _, err := stmt.Exec(f.Name, f.Type, f.Lat, f.Lon, f.Importance, f.Country, f.Locality); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PopulateFTS fills the FTS index from features in one shot. We skip sync
// triggers because the index is built once, never incrementally updated.
// ponytail: no triggers; add them only if we ever do incremental updates.
func PopulateFTS(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO features_fts(rowid, name, locality, country)
		SELECT id, name, locality, country FROM features`)
	return err
}

// importanceWeight blends BM25 relevance with the precomputed importance
// score. bm25() returns lower-is-better; subtracting importance pulls
// prominent places up. ponytail: tuned by eye; expose as a flag when a real
// query-test set demands tuning.
const importanceWeight = 5.0

func ftsQuery(q string) string {
	var b strings.Builder
	for i, tok := range strings.Fields(q) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteByte('"')
		b.WriteString(strings.ReplaceAll(tok, `"`, `""`))
		b.WriteString(`"*`)
	}
	return b.String()
}

func Search(db *sql.DB, q string, limit int) ([]Feature, error) {
	match := ftsQuery(q)
	if match == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := db.Query(`
SELECT f.name, f.type, f.lat, f.lon, f.importance, f.country, f.locality
FROM features_fts ft
JOIN features f ON f.id = ft.rowid
WHERE features_fts MATCH ?
ORDER BY bm25(features_fts) - ? * f.importance
LIMIT ?`, match, importanceWeight, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feature
	for rows.Next() {
		var f Feature
		if err := rows.Scan(&f.Name, &f.Type, &f.Lat, &f.Lon, &f.Importance, &f.Country, &f.Locality); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
