package main

import (
	"database/sql"
	"encoding/json"
	"math"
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
  locality   TEXT,
  alt        TEXT,
  names      TEXT, -- JSON map of name:<lang> tags; "" when none
  wikidata   TEXT
);
CREATE VIRTUAL TABLE IF NOT EXISTS features_fts USING fts5(
  name, alt, locality, country,
  content='features', content_rowid='id',
  tokenize="unicode61 remove_diacritics 2"
);
CREATE VIRTUAL TABLE IF NOT EXISTS features_rtree USING rtree(
  id, minLat, maxLat, minLon, maxLon
);`)
	return err
}

func InsertFeatures(db *sql.DB, feats []Feature) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO features(name,type,lat,lon,importance,country,locality,alt,names,wikidata) VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, f := range feats {
		var names string
		if len(f.Names) > 0 {
			b, _ := json.Marshal(f.Names)
			names = string(b)
		}
		if _, err := stmt.Exec(f.Name, f.Type, f.Lat, f.Lon, f.Importance, f.Country, f.Locality, f.Alt, names, f.Wikidata); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PopulateFTS fills the FTS index from features in one shot. We skip sync
// triggers because the index is built once, never incrementally updated.
// ponytail: no triggers; add them only if we ever do incremental updates.
func PopulateFTS(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO features_fts(rowid, name, alt, locality, country)
		SELECT id, name, alt, locality, country FROM features`)
	return err
}

// PopulateRtree fills the spatial index (points: min == max). Call once after
// all inserts, alongside PopulateFTS.
func PopulateRtree(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO features_rtree(id, minLat, maxLat, minLon, maxLon)
		SELECT id, lat, lat, lon, lon FROM features`)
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
		b.WriteByte('"')
		// Prefix-match words (autocomplete-ish); match house numbers and
		// postcodes exactly, so "1" doesn't also hit "18".
		if !isNumeric(tok) {
			b.WriteByte('*')
		}
	}
	return b.String()
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// rowScanner is satisfied by both *sql.Row and *sql.Rows.
type rowScanner interface{ Scan(...any) error }

// featureCols is the shared SELECT projection scanFeature expects.
const featureCols = `f.name, f.type, f.lat, f.lon, f.importance, f.country, f.locality, f.names`

// scanFeature reads a featureCols row, decoding the localized-name JSON and
// deriving NameEn (== Names["en"]) so callers get both for free.
func scanFeature(s rowScanner) (Feature, error) {
	var f Feature
	var names string
	if err := s.Scan(&f.Name, &f.Type, &f.Lat, &f.Lon, &f.Importance, &f.Country, &f.Locality, &names); err != nil {
		return f, err
	}
	if names != "" {
		json.Unmarshal([]byte(names), &f.Names)
		f.NameEn = f.Names["en"]
	}
	return f, nil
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
SELECT `+featureCols+`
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
		f, err := scanFeature(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Reverse returns the nearest named feature to a point, searching ever-wider
// boxes until one is found. Returns nil if nothing lies within ~5° (e.g. open
// ocean). ponytail: pure nearest feature; "which admin area contains this
// point" needs boundary polygons, which we don't index.
func Reverse(db *sql.DB, lat, lon float64) (*Feature, error) {
	for _, d := range []float64{0.05, 0.25, 1.0, 5.0} {
		f, err := nearestWithin(db, lat, lon, d)
		if err != nil {
			return nil, err
		}
		if f != nil {
			return f, nil
		}
	}
	return nil, nil
}

// reverseImportanceWeight gives prominent features a "pull" in reverse lookups:
// the order key is dist² minus weight·importance, so a landmark (the Eiffel
// Tower, a major peak or lake) wins over a mundane street a little closer,
// while a low-importance POI does not. Replaces the old blanket POI demotion,
// which hid every POI behind any nearby place/street.
// ponytail: tuned by eye to ~a few hundred metres of pull for a top landmark;
// expose as a flag if a real query-test set demands tuning.
const reverseImportanceWeight = 1e-5

func nearestWithin(db *sql.DB, lat, lon, d float64) (*Feature, error) {
	// Longitude degrees shrink toward the poles; scale them by cos(lat) so the
	// distance ordering is roughly metric. ponytail: planar, fine at this
	// scale; antimeridian wrap ignored.
	cosLat := math.Cos(lat * math.Pi / 180)
	k := cosLat * cosLat
	row := db.QueryRow(`
SELECT `+featureCols+`
FROM features_rtree r JOIN features f ON f.id = r.id
WHERE r.minLat >= ? AND r.maxLat <= ? AND r.minLon >= ? AND r.maxLon <= ?
ORDER BY (f.lat-?)*(f.lat-?) + (f.lon-?)*(f.lon-?)*? - ? * f.importance
LIMIT 1`,
		lat-d, lat+d, lon-d, lon+d,
		lat, lat, lon, lon, k, reverseImportanceWeight,
	)
	f, err := scanFeature(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}
