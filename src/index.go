package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

func OpenIndex(path string) (*sql.DB, error) {
	return sql.Open("sqlite", path)
}

// Index is a serving handle: the database plus capabilities probed once at
// open, so queries can take fast paths only when the file supports them.
// Older index files simply keep the original rtree/FTS paths.
type Index struct {
	*sql.DB
	typeIdx bool // features_type_loc btree exists → typed reverse/nearby fast path
	promIdx bool // features_prominent partial btree (importance >= 0.3) exists → nearby fast path
	notable bool // features_notable partial btree (importance > 0.2) exists → nearby fast path below 0.3 too
	ordered bool // user_version >= 2: rowids descend by importance → capped search
	hasOSM  bool // osm column exists → stable ids in responses, /nearby ?exclude=
	hasCat  bool // cat column exists → category words ("bibliothek") reach amenity=library
}

// NewIndex wraps an opened database, probing for the optional b-tree indexes
// added by newer builds. Best-effort: a probe failure leaves the flags false,
// and the original query paths still work.
func NewIndex(db *sql.DB) *Index {
	idx := &Index{DB: db}
	var version int
	if db.QueryRow(`PRAGMA user_version`).Scan(&version) == nil {
		idx.ordered = version >= 2
	}
	var n int
	if db.QueryRow(`SELECT count(*) FROM pragma_table_info('features') WHERE name = 'osm'`).Scan(&n) == nil {
		idx.hasOSM = n > 0
	}
	if db.QueryRow(`SELECT count(*) FROM pragma_table_info('features') WHERE name = 'cat'`).Scan(&n) == nil {
		idx.hasCat = n > 0
	}
	rows, err := db.Query(`SELECT name FROM sqlite_schema
		WHERE type='index' AND name IN ('features_type_loc','features_prominent','features_notable')`)
	if err != nil {
		return idx
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			switch n {
			case "features_type_loc":
				idx.typeIdx = true
			case "features_prominent":
				idx.promIdx = true
			case "features_notable":
				idx.notable = true
			}
		}
	}
	return idx
}

// OpenReadOnlyIndex opens and validates an existing serving index. sql.Open is
// lazy, so Ping and the schema probe are both required to make a missing or
// malformed index fail at startup rather than on the first request.
func OpenReadOnlyIndex(path string) (*Index, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Set("mode", "ro")
	// ~1GB page cache per connection; with the pool capped at 4 below that is
	// a ~4GB ceiling. The two must ship together: this pragma with an
	// unbounded pool measured 2.3x WORSE under load (16 x 1GB caches evict
	// the OS page cache).
	q.Add("_pragma", "cache_size(-1000000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	closeOnError := func(err error) (*Index, error) {
		db.Close()
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return closeOnError(err)
	}
	var objects int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema
		WHERE name IN ('features', 'features_fts', 'features_rtree')`).Scan(&objects); err != nil {
		return closeOnError(err)
	}
	if objects != 3 {
		return closeOnError(fmt.Errorf("invalid geocoder index schema: found %d of 3 required objects", objects))
	}
	return NewIndex(db), nil
}

// featuresDDL and featureInsertCols are the single source for the features
// table shape — shared by CreateSchema, InsertFeatures and OrderByImportance
// so the reorder step can never silently drop a newly added column.
const featuresDDL = `(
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
  wikidata   TEXT,
  osm        TEXT, -- "n"/"w" + OSM id; stable across rebuilds, unlike rowid
  cat        TEXT  -- OSM category values ("library", "place of worship"); searched, not shown
)`

const featureInsertCols = `name,type,lat,lon,importance,country,locality,alt,names,wikidata,osm,cat`

func CreateSchema(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS features` + featuresDDL + `;
CREATE VIRTUAL TABLE IF NOT EXISTS features_fts USING fts5(
  name, alt, locality, country, cat,
  content='features', content_rowid='id',
  tokenize="unicode61 remove_diacritics 2",
  prefix='1 2 3'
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
	stmt, err := tx.Prepare(`INSERT INTO features(` + featureInsertCols + `) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, f := range feats {
		var names string
		if len(f.Names) > 0 || len(f.AltNames) > 0 {
			m := f.Names
			if len(f.AltNames) > 0 {
				m = maps.Clone(f.Names)
				if m == nil {
					m = map[string]string{}
				}
				m[altNamesKey] = strings.Join(f.AltNames, ";")
			}
			b, _ := json.Marshal(m)
			names = string(b)
		}
		if _, err := stmt.Exec(f.Name, f.Type, f.Lat, f.Lon, f.Importance, f.Country, f.Locality, f.Alt, names, f.Wikidata, f.OSM, f.Cat); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PopulateFTS fills the FTS index from features in one shot. We skip sync
// triggers because the index is built once, never incrementally updated.
// ponytail: no triggers; add them only if we ever do incremental updates.
func PopulateFTS(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO features_fts(rowid, name, alt, locality, country, cat)
		SELECT id, name, alt, locality, country, cat FROM features`)
	return err
}

// PopulateRtree fills the spatial index (points: min == max). Call once after
// all inserts, alongside PopulateFTS.
func PopulateRtree(db *sql.DB) error {
	_, err := db.Exec(`INSERT INTO features_rtree(id, minLat, maxLat, minLon, maxLon)
		SELECT id, lat, lat, lon, lon FROM features`)
	return err
}

// CreateAttributeIndexes adds the btree fast-path indexes (typed spatial
// lookups; the notable-feature slice /nearby filters to). features_notable
// replaces the older features_prominent (importance >= 0.3), which files built
// before it still carry and the server still uses: the wider predicate also
// covers min_importance=0.2…0.3 — hamlets, neighbourhoods, article-less peaks —
// which otherwise fell back to the ~150x slower rtree scan. Called
// after the bulk insert — building an index once beats maintaining it during
// 244M inserts — and safe to run on an existing index file to upgrade it in
// place, no rebuild needed.
func CreateAttributeIndexes(db *sql.DB) error {
	_, err := db.Exec(`
CREATE INDEX IF NOT EXISTS features_type_loc ON features(type, lat, lon, importance);
CREATE INDEX IF NOT EXISTS features_notable ON features(lat, lon, importance) WHERE importance > ` + notableFloorSQL + `;`)
	return err
}

// prominentFloor is /nearby's default importance cutoff AND the predicate of
// the older partial index features_prominent; notableFloor (exclusive: plain
// POIs sit at exactly 0.2) is the predicate of features_notable. Nearby's fast
// path writes the matching floor as a SQL literal so the planner can prove the
// partial index applies; a mismatch silently falls back to the ~100x slower
// rtree scan.
const (
	prominentFloor = 0.3
	notableFloor   = 0.2
)

var (
	prominentFloorSQL = strconv.FormatFloat(prominentFloor, 'g', -1, 64)
	notableFloorSQL   = strconv.FormatFloat(notableFloor, 'g', -1, 64)
)

// OrderByImportance rewrites features so rowids ascend by descending
// importance. FTS5 streams matches in rowid order, so on such an index "the
// first K matches" are "the K most important matches" — what lets searchRows
// cap broad queries instead of ranking millions of candidates. Must run after
// importance/country are final and before PopulateFTS/PopulateRtree (both
// snapshot ids). Stamps user_version=3: >=2 is the ordered marker NewIndex
// probes for; 3 additionally means the importance formula is post-64cb42c
// (Wikipedia-gated wikidata bump), which keeps adjust-importance.sh — whose
// job is retrofitting that formula onto version-2 files — from ever
// subtracting from a fresh build.
func OrderByImportance(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE features_ordered` + featuresDDL + `;
INSERT INTO features_ordered(` + featureInsertCols + `)
  SELECT ` + featureInsertCols + `
  FROM features ORDER BY importance DESC;
DROP TABLE features;
ALTER TABLE features_ordered RENAME TO features;
PRAGMA user_version = 3;`)
	return err
}

// importanceWeight blends BM25 relevance with the precomputed importance
// score. bm25() returns lower-is-better; subtracting importance pulls
// prominent places up. ponytail: tuned by eye; expose as a flag when a real
// query-test set demands tuning.
const importanceWeight = 5.0

func ftsQuery(q string) string { return ftsQueryOpt(q, true, false) }

// textCols are the columns a query word searches; cat is reached only
// through catWords, so "school" stays a name word and "place" never hits
// "place of worship".
const textCols = "{name alt locality country}"

// queryTokens splits a query into words, dropping free-standing punctuation
// ("mont blanc / monte bianco", "marks & spencer"): such a token is an empty
// FTS5 phrase, and ANDing an empty phrase matches nothing.
func queryTokens(q string) []string {
	return slices.DeleteFunc(strings.Fields(q), func(t string) bool {
		return !strings.ContainsFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
	})
}

// ftsQueryOpt builds the MATCH expression: each word ANDed, prefix-matched
// unless numeric or prefix is off. cats (an index with the cat column) scopes
// words to textCols and lets a whole word that names a category also match
// that category: "bibliothek" → (… OR cat:"library").
func ftsQueryOpt(q string, prefix, cats bool) string {
	var b strings.Builder
	for i, tok := range queryTokens(q) {
		if i > 0 {
			// Explicit AND: FTS5's implicit AND is not accepted next to the
			// parenthesised OR group below.
			b.WriteString(" AND ")
		}
		// Prefix-match words (autocomplete-ish); match house numbers and
		// postcodes exactly, so "1" doesn't also hit "18".
		star := ""
		if prefix && !isNumeric(tok) {
			star = "*"
		}
		quoted := func(t string) string { return `"` + strings.ReplaceAll(t, `"`, `""`) + `"` + star }
		// "zuerich" also matches "Zürich": the tokenizer folds ü→u, not ü→ue.
		term := quoted(tok)
		if alt := unUmlaut(tok); alt != strings.ToLower(tok) {
			term = "(" + quoted(tok) + " OR " + quoted(alt) + ")"
		}
		if !cats {
			b.WriteString(term)
			continue
		}
		term = textCols + ":" + term
		if vals := catValues(tok); vals != nil && !isNumeric(tok) {
			for _, v := range vals {
				term += ` OR cat:"` + catToken(v) + `"`
			}
			term = "(" + term + ")"
		}
		b.WriteString(term)
	}
	return b.String()
}

// unUmlaut undoes the ASCII transliteration of German umlauts (ae/oe/ue →
// a/o/u), word by word, so "zuerich"/"muenchen" reach the diacritic-folded
// index terms. A digraph ending the word is left alone: that is "avenue",
// "rue", "blue", "hague" — never an umlaut — and a variant there only doubles
// the work of every street address.
// ponytail: blind digraph replace otherwise — "neuer" also tries "neur", which
// only adds candidates; a dictionary is the upgrade if those ever rank badly.
var umlautDigraphs = strings.NewReplacer("ae", "a", "oe", "o", "ue", "u")

func unUmlaut(s string) string {
	toks := strings.Fields(strings.ToLower(s))
	for i, t := range toks {
		if strings.HasSuffix(t, "e") {
			toks[i] = umlautDigraphs.Replace(t[:len(t)-1]) + "e"
		} else {
			toks[i] = umlautDigraphs.Replace(t)
		}
	}
	return strings.Join(toks, " ")
}

// hasShortToken reports a 1-2 character word in the query. bm25 computes each
// phrase's document frequency by walking its whole doclist — 53M rows for
// "a"*, ~0.5s per such token on the planet — and for prefixes that short it
// adds nothing over importance anyway, so the capped path skips it.
func hasShortToken(q string) bool {
	for _, tok := range queryTokens(q) {
		tok = strings.TrimFunc(tok, unicode.IsPunct) // "st." is the token "st"
		if !isNumeric(tok) && utf8.RuneCountInString(tok) < 3 {
			return true
		}
	}
	return false
}

// ErrQueryTooBroad reports a query whose FTS candidate set is too large to
// rank interactively even with prefix expansion disabled.
var ErrQueryTooBroad = errors.New("query too broad: add more characters")

// maxSearchCandidates caps how many FTS candidate rows the ranked search will
// score and sort. Ranking cost is linear in candidates (~34s for the 5.5M of
// "par"* on the planet index); counting them first is ~100x cheaper than
// ranking them. Only guards v1 indexes and bbox queries — elsewhere the v2
// capped path makes broad queries cheap. ponytail: a var only so tests can
// lower it.
var maxSearchCandidates = 1_000_000

// searchCandidateCap is how many rowid-ordered FTS matches the v2 capped path
// reranks. Planet-verified headroom: the deepest candidate the top-10 for
// "paris"*/"zur"* actually needed was #414. ponytail: a var only so tests can
// lower it.
var searchCandidateCap = 1000

// probeCandidateCap bounds the exact-name probe on v2, deeper than the broad
// cap because the probe's whole job is surviving crowds of more-important
// names that merely contain the token ("Santa" the village vs the thousand
// Santa Cruzes above it). ponytail: 5x headroom, eyeballed; raise if a real
// exact name hides deeper.
var probeCandidateCap = 5000

// capsSearch reports whether searchRows may cap this query's FTS candidates.
// The cap keeps the most important matches globally, so it must not apply
// when a bbox or type filter could exclude all of them, nor when a Center
// would have pulled a near-center minor match up from beyond the cap.
// Search's guard mirrors this: whatever runs uncapped gets candidate-counted
// first.
func (db *Index) capsSearch(sq SearchQuery) bool {
	return db.ordered && sq.BBox == nil && sq.Center == nil && len(sq.Types) == 0
}

// ftsCandidates counts FTS matches, stopping at maxSearchCandidates+1: past
// the cap the count can only change HOW MUCH too broad the query is, and a
// full count of q=a's 53M matches costs ~12s where the bounded one is sub-s.
func ftsCandidates(ctx context.Context, db *Index, match string) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT 1 FROM features_fts WHERE features_fts MATCH ? LIMIT ?)`,
		match, maxSearchCandidates+1).Scan(&n)
	return n, err
}

// clampLimit applies the shared page-size rule: default 10, at most 50.
func clampLimit(n int) int {
	if n <= 0 {
		return 10
	}
	return min(n, 50)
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

// featureCols is the shared SELECT projection scanFeature expects; cols()
// appends the osm column when the file has it (older indexes don't), so one
// binary serves both generations.
const featureCols = `f.name, f.type, f.lat, f.lon, f.importance, f.country, f.locality, f.names, f.wikidata`

func (db *Index) cols() string {
	if db.hasOSM {
		return featureCols + `, f.osm`
	}
	return featureCols + `, ''`
}

// scanFeature reads a cols() row, decoding the localized-name JSON and
// deriving NameEn (== Names["en"]) so callers get both for free.
func scanFeature(s rowScanner) (Feature, error) {
	var f Feature
	var names string
	if err := s.Scan(&f.Name, &f.Type, &f.Lat, &f.Lon, &f.Importance, &f.Country, &f.Locality, &names, &f.Wikidata, &f.OSM); err != nil {
		return f, err
	}
	if names != "" {
		json.Unmarshal([]byte(names), &f.Names)
		f.NameEn = f.Names["en"]
		f.AltNames = liftAltNames(f.Names)
	}
	return f, nil
}

// altNamesKey holds a row's alt_name/official_name values, ";"-joined, in
// the names JSON column: no schema change, and older binaries just see one
// more entry. It is not a language, so readers lift it out of the map.
const altNamesKey = "alt_name"

func liftAltNames(names map[string]string) []string {
	v, ok := names[altNamesKey]
	if !ok {
		return nil
	}
	delete(names, altNamesKey)
	return strings.Split(v, ";")
}

// SearchQuery is the input to Search. Center and BBox are optional spatial
// hints in GeoJSON lon,lat order: BBox hard-filters results to a box, Center
// soft-biases the ranking toward a point.
type SearchQuery struct {
	Text   string
	Limit  int
	Center *[2]float64 // lon, lat — proximity bias; nil to skip
	BBox   *[4]float64 // minLon, minLat, maxLon, maxLat — hard filter; nil to skip
	Types  []string    // restrict to these feature types (e.g. peak,water); empty = all

	cats     []string // set by searchPass: category values the query names, boosted in the ranking
	smallBox bool     // set by searchPass: BBox holds few enough rows to drive the search from the rtree
}

// catBoost lifts a row whose category the query named ("bibliothek" on an
// amenity=library) above rows that only carry the word in their name
// (Bibliothekstrasse): 1.0 in the order key is 0.2 of importance, a POI's
// whole base score. ponytail: eyeballed on the Switzerland extract.
const catBoost = 1.0

// maxBoxRows is how many indexed rows a bbox may hold for searchRows to
// filter the FTS matches against the box's rtree ids (0.05 s warm for
// central Zürich's 65k) instead of joining every match to its row (5 s).
// Bigger boxes keep the guarded path. ponytail: eyeballed; measure before raising.
var maxBoxRows = 300_000

// boxRows counts the rows in a bbox, stopping past maxBoxRows.
func boxRows(ctx context.Context, db *Index, b [4]float64) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM features_rtree
		WHERE maxLon >= ? AND minLon <= ? AND maxLat >= ? AND minLat <= ? LIMIT ?)`,
		b[0], b[2], b[1], b[3], maxBoxRows+1).Scan(&n)
	return n, err
}

// proximityWeight scales the cos-corrected squared-degree distance penalty added
// to the order key when a Center is supplied: nearer matches sort first. ~111 km
// (1°) adds ~2 to the key — a moderate nudge that mostly disambiguates same-name
// places without overriding a clearly better name match nearby.
// ponytail: eyeballed; expose as a flag when a query-test set demands tuning.
const proximityWeight = 2.0

func Search(ctx context.Context, db *Index, sq SearchQuery) ([]Feature, error) {
	limit := clampLimit(sq.Limit)
	exact, main, err := searchPass(ctx, db, sq, sq.Text, "", limit)
	if err != nil {
		return nil, err
	}
	// "paris france", "bahnhofstrasse 1 zürich schweiz": the country column
	// holds ISO codes, so a trailing country NAME matches nothing useful (and
	// as an AND term it can empty the result). Read it as a filter instead and
	// run the rest of the query inside that country. Both readings compete:
	// exact names from either are ranked by importance, so "new mexico" still
	// leads with the US state rather than something called "New" in Mexico.
	// Best-effort: the plain reading above already stands on its own.
	if rest, cc := splitCountry(sq.Text); cc != "" {
		if e2, m2, err := searchPass(ctx, db, sq, rest, cc, limit); err == nil {
			// The country reading's broad rows lead unless only the plain
			// reading found an exact name ("new guinea" is not "new…" in Guinea).
			if len(exact) > 0 && len(e2) == 0 {
				main = append(main, m2...)
			} else {
				main = append(m2, main...)
			}
			exact = append(exact, e2...)
			slices.SortStableFunc(exact, func(a, b Feature) int { return cmp.Compare(b.Importance, a.Importance) })
		}
	}

	cityBeforeState(exact)
	out := make([]Feature, 0, limit)
	add := func(f Feature) {
		for _, g := range out {
			if sameFeature(f, g) {
				return // keep the earlier (better-ranked) row
			}
		}
		out = append(out, f)
	}
	for _, f := range exact {
		add(f)
	}
	for _, f := range main {
		add(f)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// cityBeforeState moves an exact-name city ahead of the same-named state it
// lies in: "new york" and "são paulo" mean the city more often than the
// state, whose importance is higher. A namesake elsewhere (Florida in Cuba,
// Ontario in California) stays behind the state. Needs the boundaries.
func cityBeforeState(exact []Feature) {
	if bounds == nil {
		return
	}
	for i := 0; i < len(exact); i++ {
		st := exact[i]
		if st.Type != "state" || st.OSM == "" {
			continue
		}
		for j := i + 1; j < len(exact); j++ {
			c := exact[j]
			if c.Type != "city" || c.Country != st.Country {
				continue
			}
			chain, _, err := bounds.chain(c.Lat, c.Lon, "", c.Country)
			if err != nil || !slices.ContainsFunc(chain, func(a AdminArea) bool { return a.OSM == st.OSM }) {
				continue
			}
			copy(exact[i+1:j+1], exact[i:j])
			exact[i] = c
			i++ // the state now sits one further on
			break
		}
	}
}

// countryByName maps a folded country name in any language OSM carries
// ("france", "schweiz", "suisse") to its ISO code; set once at startup from
// the same place=country rows as countryNames. Nil disables the country
// reading of queries.
var countryByName map[string]string

// indexCountryNames inverts LoadCountryNames' result for splitCountry. A name
// claimed by two countries is dropped as ambiguous.
func indexCountryNames(names map[string]map[string]string) map[string]string {
	m := map[string]string{}
	for cc, byLang := range names {
		for _, n := range byLang {
			k := foldKey(n)
			if prev, ok := m[k]; ok && prev != cc {
				m[k] = "" // ambiguous; kept as a tombstone so a third claim can't revive it
			} else if !ok {
				m[k] = cc
			}
		}
	}
	return m
}

// splitCountry peels a trailing country name (longest first) off a query:
// "paris, france" → ("paris,", "FR"). cc is "" when the query does not end in
// one or would be nothing but the country.
func splitCountry(q string) (rest, cc string) {
	toks := queryTokens(q)
	for n := min(5, len(toks)-1); n >= 1; n-- {
		if cc := countryByName[foldKey(strings.Join(toks[len(toks)-n:], " "))]; cc != "" {
			return strings.Join(toks[:len(toks)-n], " "), cc
		}
	}
	return "", ""
}

// searchPass runs one reading of the query — text, optionally restricted to a
// country — and returns its exact-name rows and its broad ranked rows.
func searchPass(ctx context.Context, db *Index, sq SearchQuery, text, cc string, limit int) (exact, main []Feature, err error) {
	match := ftsQueryOpt(text, true, db.hasCat)
	if match == "" {
		return nil, nil, nil
	}
	if db.hasCat {
		for _, tok := range queryTokens(text) {
			for _, v := range catValues(tok) {
				if v = catToken(v); !slices.Contains(sq.cats, v) {
					sq.cats = append(sq.cats, v)
				}
			}
		}
	}
	if sq.BBox != nil && !db.capsSearch(sq) {
		n, err := boxRows(ctx, db, *sq.BBox)
		sq.smallBox = err == nil && n <= maxBoxRows
	}
	// in() scopes a MATCH expression to the country, when there is one.
	in := func(expr string) string {
		if cc == "" {
			return expr
		}
		return "(" + expr + `) AND country:"` + strings.ToLower(cc) + `"`
	}

	// Guard: a short prefix ("par"*, "a"*) expands to millions of candidate
	// rows, and the blended ORDER BY forces scoring+joining+sorting every one
	// before LIMIT — tens of seconds on the serialized driver. Probe the
	// candidate count first (cheap); degrade to exact tokens, then to a typed
	// error the handler maps to 422. A first-count error falls through
	// unguarded so a malformed MATCH still surfaces from the main query as
	// before. Capped queries need no guard: searchRows never ranks more than
	// the cap there.
	// A small bbox needs no guard: its rtree ids bound the work, however
	// many rows match the words elsewhere on the planet.
	if !db.capsSearch(sq) && !sq.smallBox {
		if n, err := ftsCandidates(ctx, db, in(match)); err == nil && n > maxSearchCandidates {
			// Narrow step by step: without the category words (exactly the
			// query an index without them ran), then without prefixes.
			fallbacks := []string{ftsQueryOpt(text, true, false), ftsQueryOpt(text, false, false)}
			for i, m := range fallbacks {
				if i == 0 && m == match {
					continue
				}
				if n, err = ftsCandidates(ctx, db, in(m)); err != nil {
					return nil, nil, err
				}
				if match = m; n <= maxSearchCandidates {
					sq.cats = nil
					break
				}
			}
			if n > maxSearchCandidates {
				return nil, nil, ErrQueryTooBroad
			}
		}
	}

	// The broad ranked result: prefix-matched, scored by bm25 + importance.
	// 2x over-fetch feeds the duplicate collapse in Search without emptying
	// the page.
	if db.capsSearch(sq) && (hasShortToken(text) || cc != "") {
		// bm25 is too costly here: see hasShortToken, and a country term is the
		// same problem — its doclist is every feature in the country (~1s for
		// "berlin germany"). bm25's useful effect on a short prefix was
		// preferring rows matched by their own name over rows matched through a
		// translation ("zü" → Zürich, not every country the Dutch call
		// "Zuid-…"), so take name matches first, by importance, and only top up
		// from the other columns.
		if main, err = searchRows(ctx, db, in("name:("+match+")"), sq, 2*limit, false); err != nil {
			return nil, nil, err
		}
		if len(main) < 2*limit {
			rest, err := searchRows(ctx, db, in(match), sq, 2*limit, false)
			if err != nil {
				return nil, nil, err
			}
			main = append(main, rest...) // duplicates collapse in Search
		}
	} else if main, err = searchRows(ctx, db, in(match), sq, 2*limit, true); err != nil {
		return nil, nil, err
	}

	// An exact-name probe, ordered by importance alone. bm25 punishes a rich
	// entry for its many alt-name translations, so for an exact match it's the
	// wrong signal — it buries "Paris" (city, many languages) under small US
	// towns named Paris, and "Säntis" (the peak) under "Santiso". This probe
	// guarantees the most prominent exact-name match surfaces regardless of bm25.
	// It covers the alt column too, and a row is exact when its primary name OR
	// any name:<lang> equals the query: "munich" must surface München, not the
	// village in North Dakota. Best-effort: a malformed phrase must never break
	// the main result.
	// The probe over-fetches a fixed number of rows, not the caller's limit: the
	// phrase also matches names that merely contain the token ("Affoltern am
	// Albis", and with alt every "Universität München"), which can outrank the
	// exact row and would otherwise crowd it out before the filter below runs.
	// ponytail: 100 eyeballed; raise if a real query shows the exact row deeper.
	want := []string{foldKey(text), foldKey(unUmlaut(text))}
	isExact := func(f Feature) bool {
		if slices.Contains(want, foldKey(f.Name)) {
			return true
		}
		for _, n := range f.Names {
			if slices.Contains(want, foldKey(n)) {
				return true
			}
		}
		for _, n := range f.AltNames {
			if slices.Contains(want, foldKey(n)) {
				return true
			}
		}
		return false
	}
	probe, _ := searchRows(ctx, db, in(namePhrase(text)), sq, 100, false)
	return slices.DeleteFunc(probe, func(f Feature) bool { return !isExact(f) }), main, nil
}

// sameFeature reports whether two result rows describe one real-world thing.
// OSM often carries a place several times (settlement node, boundary way,
// same-named station/POIs), and a ranked list should show it once: the same
// Wikidata entity, or the same folded name within ~5 km, is a duplicate.
// Distinct same-named places (Paris TX vs Paris) sit far apart or differ in
// locality. ponytail: planar 5 km, eyeballed; O(n²) over ≤ ~100 rows.
func sameFeature(a, b Feature) bool {
	if a.Wikidata != "" && a.Wikidata == b.Wikidata {
		return true
	}
	if foldName(a.Name) != foldName(b.Name) && !hasAltName(a, b.Name) && !hasAltName(b, a.Name) {
		return false // "Zürich Hauptbahnhof" (alt_name "Zürich HB") is the same name as "Zürich HB"
	}
	if a.Locality != "" && b.Locality != "" && a.Locality != b.Locality {
		return false // e.g. same-named streets in adjacent villages
	}
	dy := (a.Lat - b.Lat) * 111
	dx := (a.Lon - b.Lon) * 111 * math.Cos(a.Lat*math.Pi/180)
	return dy*dy+dx*dx < 5*5
}

func hasAltName(f Feature, name string) bool {
	return slices.ContainsFunc(f.AltNames, func(a string) bool { return foldName(a) == foldName(name) })
}

// namePhrase builds an FTS5 column-scoped phrase that matches features whose
// name or alt names contain the query as an exact token sequence (no prefix
// wildcard), e.g. `{name alt}:("paris")`, plus the un-transliterated variant
// for "zuerich". The doubled-quote escapes any quote in the query.
func namePhrase(q string) string {
	quoted := func(t string) string { return `"` + strings.ReplaceAll(strings.TrimSpace(t), `"`, `""`) + `"` }
	expr := quoted(q)
	if alt := unUmlaut(q); alt != strings.Join(strings.Fields(strings.ToLower(q)), " ") {
		expr += " OR " + quoted(alt)
	}
	return `{name alt}:(` + expr + `)`
}

// searchRows runs one MATCH query under the shared bbox filter and proximity
// bias. withBM25 includes the bm25 relevance term in the order key (the broad
// ranked query); without it, rows order by importance (+proximity) alone — used
// by the exact-name probe, where bm25 would mis-rank.
func searchRows(ctx context.Context, db *Index, match string, sq SearchQuery, limit int, withBM25 bool) ([]Feature, error) {
	// On a v2 index rowids ascend by descending importance and FTS5 streams
	// matches in rowid order, so the first K matches ARE the K most important
	// ones — rank those instead of every candidate ("par"* has 5.5M, ~34s to
	// score+join+sort; capped it's ~0.1s with identical top results: the
	// deepest row the planet top-10 needed was #414). capsSearch exempts
	// bbox/center queries, whose winners may lie beyond the cap.
	capped := db.capsSearch(sq)
	from := `features_fts ft
JOIN features f ON f.id = ft.rowid
WHERE features_fts MATCH ?`
	args := []any{match}
	if capped {
		depth := searchCandidateCap
		if !withBM25 {
			depth = probeCandidateCap // the exact-name probe needs crowd headroom
		}
		from = `(SELECT rowid, rank FROM features_fts WHERE features_fts MATCH ? LIMIT ` +
			strconv.Itoa(depth) + `) ft
JOIN features f ON f.id = ft.rowid`
	} else if b := sq.BBox; b != nil {
		from += ` AND f.lon BETWEEN ? AND ? AND f.lat BETWEEN ? AND ?`
		args = append(args, b[0], b[2], b[1], b[3])
		if sq.smallBox {
			// The unary + keeps the planner from driving the join from the
			// rtree (one full-text evaluation per box row): the FTS scan
			// streams rowids and checks each against the box's id set. The
			// rtree's float32 edges are why the BETWEEN above stays.
			from += ` AND +ft.rowid IN (SELECT id FROM features_rtree
  WHERE maxLon >= ? AND minLon <= ? AND maxLat >= ? AND minLat <= ?)`
			args = append(args, b[0], b[2], b[1], b[3])
		}
	}
	if !capped && len(sq.Types) > 0 {
		from += ` AND f.type IN (?` + strings.Repeat(`,?`, len(sq.Types)-1) + `)`
		for _, t := range sq.Types {
			args = append(args, t)
		}
	}
	order := "- ? * f.importance"
	if withBM25 {
		if capped {
			order = "ft.rank " + order // rank == bm25() for a plain FTS5 table
		} else {
			order = "bm25(features_fts) " + order
		}
	}
	args = append(args, importanceWeight)
	if len(sq.cats) > 0 {
		// cat is "library" or "restaurant hotel": match whole tokens.
		order += " - ? * ((' ' || coalesce(f.cat, '') || ' ') LIKE ?" + strings.Repeat(" OR (' ' || coalesce(f.cat, '') || ' ') LIKE ?", len(sq.cats)-1) + ")"
		args = append(args, catBoost)
		for _, v := range sq.cats {
			args = append(args, "% "+v+" %")
		}
	}
	if c := sq.Center; c != nil {
		cosLat := math.Cos(c[1] * math.Pi / 180)
		order += " + ? * ((f.lat-?)*(f.lat-?) + (f.lon-?)*(f.lon-?)*?)"
		args = append(args, proximityWeight, c[1], c[1], c[0], c[0], cosLat*cosLat)
	}
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, `SELECT `+db.cols()+`
FROM `+from+`
ORDER BY `+order+`
LIMIT ?`, args...)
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

// diacriticFolder maps common Latin accented letters to their base form so an
// exact-name boost matches the FTS tokenizer's remove_diacritics folding.
// ponytail: a Latin-1/Latin-Extended table, not full Unicode NFD — covers
// European place names (Säntis→santis, Zürich→zurich); other scripts pass
// through lowercased, which is all boostExact needs (they compare to themselves).
var diacriticFolder = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ã", "a", "ä", "a", "å", "a", "ā", "a", "ă", "a", "ą", "a",
	"ç", "c", "ć", "c", "č", "c", "ĉ", "c", "ċ", "c",
	"è", "e", "é", "e", "ê", "e", "ë", "e", "ē", "e", "ĕ", "e", "ė", "e", "ę", "e", "ě", "e",
	"ì", "i", "í", "i", "î", "i", "ï", "i", "ī", "i", "ĭ", "i", "į", "i", "ı", "i",
	"ñ", "n", "ń", "n", "ņ", "n", "ň", "n",
	"ò", "o", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ø", "o", "ō", "o", "ŏ", "o", "ő", "o",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ū", "u", "ŭ", "u", "ů", "u", "ű", "u", "ų", "u",
	"ý", "y", "ÿ", "y", "ŷ", "y",
	"ß", "ss", "æ", "ae", "œ", "oe", "ð", "d", "þ", "th",
	"ł", "l", "ĺ", "l", "ļ", "l", "ľ", "l",
	"ŕ", "r", "ř", "r", "ŗ", "r",
	"ś", "s", "š", "s", "ş", "s", "ŝ", "s",
	"ť", "t", "ţ", "t", "ŧ", "t",
	"ź", "z", "ž", "z", "ż", "z",
	"ğ", "g", "ĝ", "g", "ġ", "g", "ģ", "g",
	"ď", "d", "đ", "d",
	"ĥ", "h", "ħ", "h", "ĵ", "j", "ķ", "k", "ŵ", "w",
)

func foldName(s string) string {
	return diacriticFolder.Replace(strings.ToLower(s))
}

// foldKey is foldName with punctuation and spacing normalized away, the way
// the FTS tokenizer sees a name: "st gallen" equals "St. Gallen".
func foldKey(s string) string {
	return strings.Join(strings.FieldsFunc(foldName(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}), " ")
}

// Reverse returns the nearest named feature to a point, searching ever-wider
// boxes until one is found. types, when non-empty, restricts candidates to
// those feature types (e.g. ["city","town","village"] → the settlement you're
// in, not the bench you're standing on). Returns nil if nothing lies within
// ~5° (e.g. open ocean). ponytail: pure nearest feature; "which admin area
// contains this point" needs boundary polygons, which we don't index.
func Reverse(ctx context.Context, db *Index, lat, lon float64, types []string) (*Feature, error) {
	// The first rung (~550m) must stay above reverseImportanceWeight's pull
	// reach sqrt(1e-5)≈0.0032° (~350m): a landmark just outside a smaller
	// first rung could no longer outpull a mundane feature inside it.
	for _, d := range []float64{0.005, 0.05, 0.25, 1.0, 5.0} {
		f, err := nearestWithin(ctx, db, lat, lon, d, types)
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

// nearbyDistanceWeight converts the cos-corrected squared-degree distance into
// an importance penalty for Nearby's ranking (importance − weight·dist²):
// prominence dominates, distance breaks ties — the Matterhorn 8 km out
// (~0.15 penalty) still outranks a hamlet next door.
// ponytail: eyeballed; expose as a flag when a query-test set demands tuning.
const nearbyDistanceWeight = 25.0

// Nearby lists features within radiusKm of a point whose importance is at
// least minImportance, ranked by importance − weight·dist² and annotated with
// DistanceM. The importance floor is what makes "what's around Zermatt" return
// villages and the Matterhorn instead of a wall of benches and streets.
// exclude drops rows by OSM id — "around Zermatt" without Zermatt itself —
// and is a no-op on index files predating the osm column.
func Nearby(ctx context.Context, db *Index, lat, lon, radiusKm, minImportance float64, types []string, limit int, exclude ...string) ([]Feature, error) {
	limit = clampLimit(limit)
	// Planar degrees with cos(lat) lon correction, like nearestWithin.
	// ponytail: fine at ≤50 km; antimeridian/pole wrap ignored.
	cosLat := math.Cos(lat * math.Pi / 180)
	k := cosLat * cosLat
	d := radiusKm / 111
	lonD := d
	if cosLat > 0.01 {
		lonD = d / cosLat
	}
	dist := `((f.lat-?)*(f.lat-?) + (f.lon-?)*(f.lon-?)*?)`
	// Over-fetch 3× for the name dedupe and the admin-area filter below. ponytail: the same name within
	// the radius is almost always the same physical thing twice in OSM (peak
	// node + summit station: "Gornergrat"); keep the better-ranked one.
	var rows *sql.Rows
	var err error
	// Which partial index covers this floor, as the literal predicate the
	// planner needs to see ("" = none; typed queries use features_type_loc).
	partial := ""
	switch {
	case len(types) > 0:
	case db.notable && minImportance > notableFloor:
		partial = `importance > ` + notableFloorSQL
	case db.promIdx && minImportance >= prominentFloor:
		partial = `importance >= ` + prominentFloorSQL
	}
	if (len(types) > 0 && db.typeIdx) || partial != "" {
		// Btree fast path: the rtree box for radius=50 around a city holds
		// ~1.1M candidates joined row-by-row just to keep the ~10k that pass
		// the importance floor (~0.9s); a covering btree scans only the typed
		// or prominent slice (~5-8ms). Two-step shape: the inner index-only
		// subquery picks the ids, features rows are read for those alone.
		bare := `((lat-?)*(lat-?) + (lon-?)*(lon-?)*?)`
		inner := `lat BETWEEN ? AND ? AND lon BETWEEN ? AND ?
    AND importance >= ? AND ` + bare + ` <= ?`
		var args []any
		if len(types) > 0 {
			inner = `type IN (?` + strings.Repeat(`,?`, len(types)-1) + `) AND ` + inner
			for _, t := range types {
				args = append(args, t)
			}
		} else {
			// The floor as a literal (not a bind) lets the planner prove the
			// partial index applies.
			inner = partial + ` AND ` + inner
		}
		args = append(args, lat-d, lat+d, lon-lonD, lon+lonD, minImportance,
			lat, lat, lon, lon, k, d*d,
			nearbyDistanceWeight, lat, lat, lon, lon, k, 3*limit,
			nearbyDistanceWeight, lat, lat, lon, lon, k, 3*limit)
		rows, err = db.QueryContext(ctx, `SELECT `+db.cols()+`
FROM features f
WHERE f.id IN (
  SELECT id FROM features
  WHERE `+inner+`
  ORDER BY importance - ? * `+bare+` DESC
  LIMIT ?)
ORDER BY f.importance - ? * `+dist+` DESC
LIMIT ?`, args...)
	} else {
		where := `r.minLat >= ? AND r.maxLat <= ? AND r.minLon >= ? AND r.maxLon <= ?
  AND f.importance >= ? AND ` + dist + ` <= ?`
		args := []any{lat - d, lat + d, lon - lonD, lon + lonD, minImportance,
			lat, lat, lon, lon, k, d * d}
		if len(types) > 0 {
			where += ` AND f.type IN (?` + strings.Repeat(`,?`, len(types)-1) + `)`
			for _, t := range types {
				args = append(args, t)
			}
		}
		args = append(args, nearbyDistanceWeight, lat, lat, lon, lon, k, 3*limit)
		rows, err = db.QueryContext(ctx, `SELECT `+db.cols()+`
FROM features_rtree r JOIN features f ON f.id = r.id
WHERE `+where+`
ORDER BY f.importance - ? * `+dist+` DESC
LIMIT ?`, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feature
	seen := map[string]bool{}
	for rows.Next() && len(out) < limit {
		f, err := scanFeature(rows)
		if err != nil {
			return nil, err
		}
		if f.OSM != "" && slices.Contains(exclude, f.OSM) {
			continue
		}
		// "Around Horgen" means places and landmarks, not the district the
		// point lies in; ?type=county still lists them.
		// ponytail: filtered after the fetch (type is not in the partial
		// index), covered by the over-fetch; a page can come up short where
		// most prominent rows are admin areas.
		if len(types) == 0 && (f.Type == "county" || f.Type == "municipality") {
			continue
		}
		if n := foldName(f.Name); seen[n] {
			continue
		} else {
			seen[n] = true
		}
		dy := f.Lat - lat
		dx := (f.Lon - lon) * cosLat
		f.DistanceM = math.Round(math.Sqrt(dy*dy+dx*dx) * 111195) // mean metres per degree
		out = append(out, f)
	}
	return out, rows.Err()
}

const areaTypesSQL = `'river','sea','bay','continent','range','desert','valley','park','county','municipality','postcode'`

func nearestWithin(ctx context.Context, db *Index, lat, lon, d float64, types []string) (*Feature, error) {
	// Longitude degrees shrink toward the poles; scale them by cos(lat) so the
	// distance ordering is roughly metric. ponytail: planar, fine at this
	// scale; antimeridian wrap ignored.
	cosLat := math.Cos(lat * math.Pi / 180)
	k := cosLat * cosLat
	var row *sql.Row
	if len(types) > 0 && db.typeIdx {
		// Typed lookups skip the rtree: the (type,lat,lon,…) btree prunes by
		// type before scanning the box, which the rtree cannot — a 5° box over
		// Europe holds ~45M rtree candidates (~4min to join and sort), but only
		// the typed slice of a lat band here (~50ms). Two-step shape on
		// purpose: the inner covering-index subquery never touches the wide
		// features rows until the single winner is known.
		args := make([]any, 0, len(types)+10)
		for _, t := range types {
			args = append(args, t)
		}
		args = append(args, lat-d, lat+d, lon-d, lon+d, lat, lat, lon, lon, k, reverseImportanceWeight)
		row = db.QueryRowContext(ctx, `
SELECT `+db.cols()+` FROM features f WHERE f.id = (
  SELECT id FROM features
  WHERE type IN (?`+strings.Repeat(`,?`, len(types)-1)+`) AND lat BETWEEN ? AND ? AND lon BETWEEN ? AND ?
  ORDER BY (lat-?)*(lat-?) + (lon-?)*(lon-?)*? - ? * importance
  LIMIT 1)`, args...)
	} else {
		where := `r.minLat >= ? AND r.maxLat <= ? AND r.minLon >= ? AND r.maxLon <= ?`
		args := []any{lat - d, lat + d, lon - d, lon + d}
		if len(types) == 0 {
			// Areas indexed as one arbitrary point (a river's node mean, a
			// district on its seat, a postcode centroid) are not "what is
			// here"; ask for them with ?type=.
			where += ` AND f.type NOT IN (` + areaTypesSQL + `)`
		}
		if len(types) > 0 {
			where += ` AND f.type IN (?` + strings.Repeat(`,?`, len(types)-1) + `)`
			for _, t := range types {
				args = append(args, t)
			}
		}
		args = append(args, lat, lat, lon, lon, k, reverseImportanceWeight)
		row = db.QueryRowContext(ctx, `
SELECT `+db.cols()+`
FROM features_rtree r JOIN features f ON f.id = r.id
WHERE `+where+`
ORDER BY (f.lat-?)*(f.lat-?) + (f.lon-?)*(f.lon-?)*? - ? * f.importance
LIMIT 1`, args...)
	}
	f, err := scanFeature(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// LoadCountryNames maps ISO code → localized country names ("" → the feature's
// primary name) from the indexed place=country features, letting responses say
// "Switzerland"/"Schweiz" instead of "CH" in any language OSM carries — no
// bundled translation table. Highest-importance feature wins per code. Needs
// the features_type_loc btree; without it (a planet-scale table scan at
// startup) we return nil and labels keep the bare code.
func LoadCountryNames(db *Index) (map[string]map[string]string, error) {
	if !db.typeIdx {
		return nil, nil
	}
	rows, err := db.Query(`SELECT country, name, names FROM features
		WHERE type = 'country' AND country <> '' ORDER BY importance DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]map[string]string{}
	for rows.Next() {
		var cc, name, names string
		if err := rows.Scan(&cc, &name, &names); err != nil {
			return nil, err
		}
		if _, ok := m[cc]; ok {
			continue
		}
		nm := map[string]string{}
		if names != "" {
			json.Unmarshal([]byte(names), &nm)
			liftAltNames(nm) // alt names are not country-filter words
		}
		nm[""] = name
		m[cc] = nm
	}
	return m, rows.Err()
}
