package main

import (
	"bufio"
	"compress/gzip"
	"database/sql"
	"io"
	"os"
	"strconv"
	"strings"
)

// LoadWikidataImportance streams Nominatim's prominence table into a
// wikidata_importance(qid, importance) table, keeping the max importance per
// Wikidata id across languages. The file is tab-delimited with a header
//
//	language	type	title	importance	wikidata_id
//
// (e.g. "en\ta\tUnited_States\t1\tQ30"); rows without a wikidata id are
// skipped. Source: https://nominatim.org/data/wikimedia-importance.csv.gz
// (despite the .csv name it is TSV). gzip is decompressed when path ends .gz.
func LoadWikidataImportance(db *sql.DB, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		r = gz
	}

	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS wikidata_importance(
		qid TEXT PRIMARY KEY, importance REAL NOT NULL)`); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO wikidata_importance(qid, importance) VALUES(?, ?)
		ON CONFLICT(qid) DO UPDATE SET importance = max(importance, excluded.importance)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20) // titles can be long; 1 MiB cap
	for first := true; sc.Scan(); {
		if first { // header row
			first = false
			continue
		}
		cols := strings.Split(sc.Text(), "\t")
		if len(cols) < 5 || cols[4] == "" { // need importance(3) + wikidata_id(4)
			continue
		}
		imp, err := strconv.ParseFloat(cols[3], 64)
		if err != nil {
			continue
		}
		if _, err := stmt.Exec(cols[4], imp); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return tx.Commit()
}

// ApplyImportance sets each feature listed in the Wikipedia prominence table
// to max(heuristic, measured) + 0.1, then drops the build-time lookup table.
// This is the prominence signal: a world landmark outranks a same-named
// replica, which a flat per-type heuristic can't do. The +0.1 "has an article"
// bump lands here — only for features in the table — not in the extract
// heuristic, where a bare wikidata tag (bot-imported for nearly every village
// on earth) would earn it too. It applies on BOTH sides of the max: granted
// only to the heuristic side, a village with a stub article (0.45 + 0.1)
// outranked the measured importance of the Rigi (0.477) and tied the
// Matterhorn (0.552), because the per-type heuristics run hotter than
// Wikipedia's scale for anything that is not a settlement.
// ponytail: max() blend — never lowers a feature, only lifts prominent ones;
// scaling Nominatim's [0,1] into our range is the knob if rankings need it.
func ApplyImportance(db *sql.DB) error {
	if _, err := db.Exec(`
UPDATE features
SET importance = 0.1 + max(importance,
  (SELECT i.importance FROM wikidata_importance i WHERE i.qid = features.wikidata))
WHERE features.wikidata <> ''
  AND EXISTS (SELECT 1 FROM wikidata_importance i WHERE i.qid = features.wikidata)`); err != nil {
		return err
	}
	_, err := db.Exec(`DROP TABLE wikidata_importance`)
	return err
}
