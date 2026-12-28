package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestSearchExactBeyondFirstHundred(t *testing.T) {
	var feats []Feature
	for i := range 152 {
		feats = append(feats, Feature{Name: fmt.Sprintf("Santa %d", i), Importance: 1})
	}
	feats = append(feats, Feature{Name: "Santa", Importance: .5})
	db := indexOf(t, feats)
	if _, err := db.Exec("PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	for _, center := range []*[2]float64{nil, {0, 0}} {
		got, err := Search(t.Context(), NewIndex(db), SearchQuery{Text: "Santa", Limit: 1, Center: center})
		if err != nil || len(got) != 1 || got[0].Name != "Santa" {
			t.Errorf("center=%v: got %+v (%v)", center, got, err)
		}
	}
}

func TestSearchAntimeridian(t *testing.T) {
	db := NewIndex(indexOf(t, []Feature{
		{Name: "Island", Lon: -179.99, Importance: .5},
		{Name: "Island", Lon: 170, Importance: .9},
		{Name: "Island", Lon: 179.99, Importance: .4},
	}))
	box, err := parseBBox("179,-1,-179,1")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*[4]float64{nil, box} {
		got, err := Search(t.Context(), db, SearchQuery{Text: "Island", Center: &[2]float64{179.999, 0}, BBox: b})
		if err != nil || len(got) == 0 || got[0].Lon != -179.99 || b != nil && len(got) != 1 {
			t.Errorf("box=%v: got %+v (%v)", b, got, err)
		}
	}
	for _, invalid := range []string{"181,-1,179,1", "179,-1,-181,1", "179,1,-179,-1"} {
		if _, err := parseBBox(invalid); err == nil {
			t.Errorf("accepted bbox %q", invalid)
		}
	}
}

// indexOf builds a throwaway index from the given features for a single test.
func indexOf(t *testing.T, feats []Feature) *sql.DB {
	t.Helper()
	db, err := OpenIndex(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, feats); err != nil {
		t.Fatal(err)
	}
	if err := PopulateFTS(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestFtsQuery(t *testing.T) {
	if got := ftsQuery("zurich bahnhofstr"); got != `"zurich"* AND "bahnhofstr"*` {
		t.Fatalf("ftsQuery = %q", got)
	}
	// House numbers match exactly (no trailing *), words still prefix-match.
	if got := ftsQuery("bahnhofstrasse 12"); got != `"bahnhofstrasse"* AND "12"` {
		t.Fatalf("ftsQuery numeric = %q", got)
	}
	if got := ftsQuery("   "); got != "" {
		t.Fatalf("empty query should yield empty MATCH, got %q", got)
	}
	// Free-standing punctuation is dropped, not ANDed as an empty phrase.
	if got := ftsQuery("marks & spencer / x"); got != `"marks"* AND "spencer"* AND "x"*` {
		t.Fatalf("ftsQuery punctuation = %q", got)
	}
	// A double-quote in input must be escaped, not break the MATCH syntax.
	if got := ftsQuery(`a"b`); got != `"a""b"*` {
		t.Fatalf("ftsQuery escape = %q", got)
	}
}

func TestSearchRanksCityOverStreet(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "zurich", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("no results for 'zurich'")
	}
	// City (importance 0.95) must outrank the street (0.15).
	if res[0].Type != "city" {
		t.Fatalf("top result type = %q, want city", res[0].Type)
	}
}

// A query in English finds a feature whose primary name is non-Latin, via the
// alt-name column (name:en / int_name).
func TestSearchMultilingual(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "tokyo", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 || res[0].Name != "東京都" {
		t.Fatalf("search 'tokyo' = %+v, want 東京都 via alt name", res)
	}
}

// Prefix/partial cases MUST pass with the single unicode61 index. Mid-word
// typos are KNOWN-DEFERRED (Task 3b) and not asserted here.
func TestSearchPrefixRecall(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"zur", "zerm", "bahnhof"} {
		res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: q, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 {
			t.Fatalf("expected prefix recall for %q", q)
		}
	}
}

// An exact (diacritic-folded) name match must beat higher-importance prefix
// matches — the Säntis case: searching "santis" should surface the peak, not
// the more "important" Santiso village / Santíssimo suburb that merely share the
// prefix. Without boostExact this returns Santiso first.
func TestSearchExactNameBoost(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Santiso", Type: "village", Lat: 42.8, Lon: -8.1, Importance: 0.70},
		{Name: "Santíssimo", Type: "suburb", Lat: -22.9, Lon: -43.5, Importance: 0.60},
		{Name: "Säntis", Type: "poi", Lat: 47.2494, Lon: 9.3432, Importance: 0.49},
	})
	for _, q := range []string{"santis", "säntis", "Säntis"} {
		res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: q, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 || res[0].Name != "Säntis" {
			t.Fatalf("query %q: top = %+v, want Säntis first", q, res)
		}
	}
}

// The exact-name probe must survive higher-ranked names that merely contain
// the query token — the Albis case: four "X am Albis" villages outrank the
// ridge named exactly "Albis", and with a small limit they used to fill the
// probe entirely, so the fold-filter dropped everything and no boost happened.
func TestSearchExactNameBoostCrowdedProbe(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Affoltern am Albis", Type: "town", Lat: 47.28, Lon: 8.45, Importance: 0.86},
		{Name: "Hausen am Albis", Type: "village", Lat: 47.24, Lon: 8.53, Importance: 0.69},
		{Name: "Aeugst am Albis", Type: "village", Lat: 47.27, Lon: 8.49, Importance: 0.68},
		{Name: "Kappel am Albis", Type: "village", Lat: 47.23, Lon: 8.53, Importance: 0.67},
		{Name: "Albisrieden", Type: "suburb", Lat: 47.37, Lon: 8.48, Importance: 0.50},
		{Name: "Albis", Type: "poi", Lat: 47.25, Lon: 8.54, Importance: 0.39},
	})
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "albis", Limit: 1, Center: &[2]float64{8.5, 47.3}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 || res[0].Name != "Albis" {
		t.Fatalf("top = %+v, want exact match Albis first", res)
	}
}

// bbox hard-filters results to the box, dropping a same-name match outside it.
func TestSearchBBoxFilter(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Central Park", Type: "poi", Lat: 47.0, Lon: 8.0, Importance: 0.3},
		{Name: "Central Park", Type: "poi", Lat: 10.0, Lon: 100.0, Importance: 0.9}, // more important, far away
	})
	// Box around the Swiss one (minLon,minLat,maxLon,maxLat).
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "central park", Limit: 5, BBox: &[4]float64{7.5, 46.5, 8.5, 47.5}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("bbox should return only the in-box match, got %d", len(res))
	}
	if res[0].Lon < 7.5 || res[0].Lon > 8.5 {
		t.Fatalf("result outside bbox: %+v", res[0])
	}
}

// center proximity-biases ranking: between two equally-important same-name
// cities, the one nearer the center sorts first.
func TestSearchCenterProximity(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Springfield", Type: "city", Lat: 39.80, Lon: -89.64, Importance: 0.5}, // IL
		{Name: "Springfield", Type: "city", Lat: 42.10, Lon: -72.59, Importance: 0.5}, // MA
	})
	cases := []struct {
		center  [2]float64 // lon, lat
		wantLon float64
	}{
		{[2]float64{-72.6, 42.1}, -72.59}, // near MA
		{[2]float64{-89.6, 39.8}, -89.64}, // near IL
	}
	for _, c := range cases {
		center := c.center
		res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "springfield", Limit: 2, Center: &center})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 || res[0].Lon != c.wantLon {
			t.Fatalf("center %v: top = %+v, want lon %v first", c.center, res, c.wantLon)
		}
	}
}

func TestSetPlaceName(t *testing.T) {
	f := Feature{Name: "Säntis", Locality: "Hundwil", Country: "CH"}
	f.setPlaceName()
	if f.PlaceName != "Säntis, Hundwil, CH" {
		t.Fatalf("place_name = %q", f.PlaceName)
	}
	// Locality repeating the name is dropped.
	g := Feature{Name: "Zürich", Locality: "Zürich", Country: "CH"}
	g.setPlaceName()
	if g.PlaceName != "Zürich, CH" {
		t.Fatalf("place_name = %q, want locality==name dropped", g.PlaceName)
	}
}

func TestSearchGuardsBroadQueries(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Paris", Type: "city", Lat: 48.85, Lon: 2.35, Importance: 0.9},
		{Name: "Parma", Type: "city", Lat: 44.80, Lon: 10.33, Importance: 0.6},
		{Name: "Par", Type: "village", Lat: 50.35, Lon: -4.70, Importance: 0.3},
	})
	old := maxSearchCandidates
	maxSearchCandidates = 2
	t.Cleanup(func() { maxSearchCandidates = old })

	// "par"* matches all 3 (> cap) → falls back to exact token "par",
	// which matches only the village → results, not an error.
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "par", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Name != "Par" {
		t.Fatalf("guarded search = %+v, want just the exact-token match Par", res)
	}

	// A longer prefix under the cap is not guarded at all.
	res, err = Search(context.Background(), NewIndex(db), SearchQuery{Text: "pari", Limit: 5})
	if err != nil || len(res) != 1 || res[0].Name != "Paris" {
		t.Fatalf("unguarded search = %+v, %v; want Paris", res, err)
	}
}

func TestSearchTooBroadIsTyped(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Par", Type: "village", Lat: 50.35, Lon: -4.70, Importance: 0.3},
		{Name: "Par", Type: "hamlet", Lat: 50.36, Lon: -4.71, Importance: 0.2},
		{Name: "Par", Type: "poi", Lat: 50.37, Lon: -4.72, Importance: 0.1},
	})
	old := maxSearchCandidates
	maxSearchCandidates = 2
	t.Cleanup(func() { maxSearchCandidates = old })

	// Even the exact token exceeds the cap → the typed error, so the handler
	// can answer 422 instead of burning the driver.
	_, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "par", Limit: 5})
	if !errors.Is(err, ErrQueryTooBroad) {
		t.Fatalf("err = %v, want ErrQueryTooBroad", err)
	}
}

// On a v2 index (rowids descend by importance, user_version=2) broad queries
// rank only the first searchCandidateCap FTS matches — which by construction
// are the most important ones — and skip the candidate-count guard.
func TestSearchCappedOnOrderedIndex(t *testing.T) {
	// Inserted in importance-DESC order, as OrderByImportance guarantees.
	db := indexOf(t, []Feature{
		{Name: "Paris", Type: "city", Lat: 48.85, Lon: 2.35, Importance: 0.9},
		{Name: "Parma", Type: "city", Lat: 44.80, Lon: 10.33, Importance: 0.6},
		{Name: "Par", Type: "village", Lat: 50.35, Lon: -4.70, Importance: 0.3},
		{Name: "Pariser Platz", Type: "poi", Lat: 52.516, Lon: 13.378, Importance: 0.2},
	})
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	idx := NewIndex(db)
	if !idx.ordered {
		t.Fatal("NewIndex did not detect user_version=2")
	}
	oldCap, oldGuard := searchCandidateCap, maxSearchCandidates
	searchCandidateCap, maxSearchCandidates = 2, 2
	t.Cleanup(func() { searchCandidateCap, maxSearchCandidates = oldCap, oldGuard })

	// All four match "par"*; the capped path considers only the 2 most
	// important, plus the exact-name probe's "Par". No guard: 4 candidates > 2
	// would have degraded to exact tokens on a v1 index.
	res, err := Search(context.Background(), idx, SearchQuery{Text: "par", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(res))
	for i, f := range res {
		names[i] = f.Name
	}
	if len(res) != 3 || res[0].Name != "Par" {
		t.Fatalf("capped search = %v, want [Par Paris Parma] (exact first, cap drops Pariser Platz)", names)
	}
	for _, f := range res {
		if f.Name == "Pariser Platz" {
			t.Fatalf("capped search leaked a beyond-cap row: %v", names)
		}
	}

	// bbox queries bypass the cap (a box may hold none of the top K rows). A
	// box too big for the rtree path keeps the guard: 4 candidates > 2
	// degrades to exact tokens → just "Par".
	box := &[4]float64{-10, 45, 20, 55}
	oldBox := maxBoxRows
	maxBoxRows = 1
	res, err = Search(context.Background(), idx, SearchQuery{Text: "par", Limit: 10, BBox: box})
	maxBoxRows = oldBox
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Name != "Par" {
		t.Fatalf("bbox capped search = %+v, want just Par via the guard's exact fallback", res)
	}
	// A small box is bounded by its rtree ids instead: every prefix match in it.
	if res, err = Search(context.Background(), idx, SearchQuery{Text: "par", Limit: 10, BBox: box}); err != nil || len(res) != 3 {
		t.Fatalf("small-box search = %+v (%v), want the three par* rows inside it (Parma is south of it)", res, err)
	}

	// Center bypasses the cap too — it would drop near-center minor matches
	// beyond the global-importance cutoff — so the guard applies the same way.
	res, err = Search(context.Background(), idx, SearchQuery{Text: "par", Limit: 10, Center: &[2]float64{-4.7, 50.35}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Name != "Par" {
		t.Fatalf("center capped search = %+v, want just Par via the guard's exact fallback", res)
	}
}

// OrderByImportance rewrites rowids into importance-DESC order and stamps
// user_version=2; search results are unchanged afterwards.
func TestOrderByImportance(t *testing.T) {
	db := indexOf(t, []Feature{ // deliberately NOT in importance order
		{Name: "Par", Type: "village", Lat: 50.35, Lon: -4.70, Importance: 0.3},
		{Name: "Paris", Type: "city", Lat: 48.85, Lon: 2.35, Importance: 0.9},
		{Name: "Parma", Type: "city", Lat: 44.80, Lon: 10.33, Importance: 0.6},
	})
	// Redo the build sequence with the ordering step in its real position:
	// order first, then populate FTS/rtree from the final ids.
	if _, err := db.Exec(`DELETE FROM features_fts; DELETE FROM features_rtree`); err != nil {
		t.Fatal(err)
	}
	if err := OrderByImportance(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateFTS(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM features WHERE id = 1`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Paris" {
		t.Fatalf("rowid 1 = %q, want the most important row Paris", name)
	}
	idx := NewIndex(db)
	if !idx.ordered {
		t.Fatal("ordered user_version not stamped")
	}
	var ver int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil || ver != 3 {
		t.Fatalf("user_version = %d (%v), want 3 — adjust-importance.sh must refuse fresh builds", ver, err)
	}
	res, err := Search(context.Background(), idx, SearchQuery{Text: "parma", Limit: 5})
	if err != nil || len(res) == 0 || res[0].Name != "Parma" {
		t.Fatalf("search after reorder = %+v, %v", res, err)
	}
}

// Search collapses rows that describe one real-world thing (shared Wikidata
// QID, or same folded name within ~5 km) while keeping genuinely distinct
// same-named places: a far-away namesake, or same-named streets in adjacent
// villages (different locality).
func TestSearchCollapsesDuplicates(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Zermatt", Type: "village", Lat: 46.0207, Lon: 7.7491, Importance: 0.7, Wikidata: "Q49290", OSM: "n1"},
		{Name: "Zermatt", Type: "poi", Lat: 46.0210, Lon: 7.7495, Importance: 0.6, Wikidata: "Q49290", OSM: "w2"},
		{Name: "Zermatt", Type: "poi", Lat: 46.0290, Lon: 7.7491, Importance: 0.5, Locality: "Zermatt", OSM: "n3"}, // station, ~1 km
		{Name: "Zermatt", Type: "hamlet", Lat: 47.5, Lon: 8.5, Importance: 0.4, OSM: "n4"},                         // far namesake: kept
		{Name: "Bahnhofstrasse", Type: "street", Lat: 46.0670, Lon: 7.7780, Importance: 0.18, Locality: "Täsch", OSM: "w5"},
		{Name: "Bahnhofstrasse", Type: "street", Lat: 46.0990, Lon: 7.7828, Importance: 0.18, Locality: "Randa", OSM: "w6"},
	})
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "Zermatt", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("want village + far namesake, got %d rows: %v", len(res), res)
	}
	if res[0].Type != "village" || res[0].OSM != "n1" {
		t.Fatalf("best-ranked duplicate should survive, got %+v", res[0])
	}

	res, err = Search(context.Background(), NewIndex(db), SearchQuery{Text: "Bahnhofstrasse", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("same-named streets in different localities must both survive, got %v", res)
	}

	// One station mapped twice, once under its alt_name.
	db = indexOf(t, []Feature{
		{Name: "Zürich Hauptbahnhof", Alt: "Zürich HB", AltNames: []string{"Zürich HB"}, Type: "poi", Lat: 47.3779, Lon: 8.5403, Importance: 0.61, OSM: "n1"},
		{Name: "Zürich HB", Type: "poi", Lat: 47.3782, Lon: 8.5401, Importance: 0.5, OSM: "n2"},
	})
	if res, _ = Search(context.Background(), NewIndex(db), SearchQuery{Text: "zürich hb", Limit: 10}); len(res) != 1 || res[0].OSM != "n1" {
		t.Fatalf("alt-name duplicate must collapse into n1, got %v", res)
	}
}

// ?type= on /search restricts results to the listed feature types, so
// "rigi type=peak" returns the mountain even where a same-named village
// would outrank it.
func TestSearchTypeFilter(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Rigi", Type: "village", Lat: -1, Lon: 120, Importance: 0.55, OSM: "n1"},
		{Name: "Rigi", Type: "peak", Lat: 47.06, Lon: 8.49, Importance: 0.48, OSM: "n2"},
	})
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "rigi", Limit: 10, Types: []string{"peak", "water"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Type != "peak" {
		t.Fatalf("type=peak,water should return only the peak, got %v", res)
	}
}

// Exact matches are recognised on any name:<lang>, through punctuation, and
// through ASCII umlaut transliteration — the munich / st gallen / zuerich
// cases, each of which used to lose to a lesser row that merely looked closer.
func TestSearchExactAcrossNamesPunctuationUmlauts(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "München", Type: "city", Importance: 1.15, Lat: 48.1, Lon: 11.6,
			Names: map[string]string{"en": "Munich", "it": "Monaco di Baviera", "pl": "Monachium", "ru": "Мюнхен"},
			Alt:   "Munich Monaco di Baviera Monachium Мюнхен Munique Mnichov Múnich Minga Münih"},
		{Name: "Munich", Type: "village", Importance: 0.64, Lat: 48.7, Lon: -98.8},
		{Name: "Monaco", Type: "country", Importance: 1.1, Lat: 43.7, Lon: 7.4},
		{Name: "St. Gallenkappel", Type: "village", Importance: 1.2, Lat: 47.24, Lon: 9.0},
		{Name: "St. Gallen", Type: "city", Importance: 1.1, Lat: 47.42, Lon: 9.37},
		{Name: "Zürich", Type: "city", Importance: 1.13, Lat: 47.37, Lon: 8.54},
		{Name: "Zürich HB", Type: "poi", Importance: 0.2, Lat: 47.378, Lon: 8.54},
		{Name: "대한민국", Type: "country", Importance: 1.3, Lat: 36, Lon: 128, Alt: "Zuid-Korea South Korea"},
		{Name: "Zuerichhorn Kiosk", Type: "poi", Importance: 0.2, Lat: 47.35, Lon: 8.55},
	})
	// Ordered index, as production builds are: exercises the capped paths.
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"munich":      "München",
		"monaco":      "Monaco", // "Monaco di Baviera" is not an exact name
		"st gallen":   "St. Gallen",
		"zuerich":     "Zürich",
		"zürich - hb": "Zürich HB", // a lone "-" must not empty the result
		"zuerich hb":  "Zürich HB", // umlaut variant inside a multi-word query
		"zü":          "Zürich",    // short prefix: own-name match beats a translation match
		"muenchen":    "München",
	} {
		res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: q, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 || res[0].Name != want {
			t.Errorf("query %q: top = %+v, want %s first", q, res, want)
		}
	}
}

func TestClampLimitAndShortToken(t *testing.T) {
	for in, want := range map[int]int{0: 10, -1: 10, 7: 7, 50: 50, 1000: 50} {
		if got := clampLimit(in); got != want {
			t.Errorf("clampLimit(%d) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]string{"zuerich": "zurich", "Muenchen HB": "munchen hb",
		"pennsylvania avenue": "pennsylvania avenue", "the hague": "the hague", "goethestrasse": "gothestrasse"} {
		if got := unUmlaut(in); got != want {
			t.Errorf("unUmlaut(%q) = %q, want %q", in, got, want)
		}
	}
	for q, want := range map[string]bool{"a": true, "zürich b": true, "zü": true, "st. gallen": true, "par": false, "bahnhofstrasse 1": false} {
		if got := hasShortToken(q); got != want {
			t.Errorf("hasShortToken(%q) = %v, want %v", q, got, want)
		}
	}
}

// A trailing country name is a filter, not a search term — the country column
// holds ISO codes — but the plain reading still competes: "new mexico" is a
// US state, not something called "New" in Mexico.
func TestSearchTrailingCountryName(t *testing.T) {
	old := countryByName
	countryByName = indexCountryNames(map[string]map[string]string{
		"FR": {"": "France", "de": "Frankreich"},
		"MX": {"": "México", "en": "Mexico"},
		"CH": {"": "Schweiz/Suisse/Svizzera/Svizra", "de": "Schweiz", "en": "Switzerland"},
		"CG": {"en": "Congo"}, "CD": {"en": "Congo"}, // ambiguous → ignored
	})
	t.Cleanup(func() { countryByName = old })
	db := indexOf(t, []Feature{
		{Name: "Paris", Type: "city", Country: "FR", Importance: 1.15, Lat: 48.85, Lon: 2.35},
		{Name: "Paris", Type: "town", Country: "US", Importance: 0.88, Lat: 33.66, Lon: -95.55},
		{Name: "Paris France Boutique", Type: "poi", Country: "SG", Importance: 0.2, Lat: 1.3, Lon: 103.8},
		{Name: "New Mexico", Type: "state", Country: "US", Importance: 1.2, Lat: 34.5, Lon: -106},
		{Name: "New", Type: "poi", Country: "MX", Importance: 0.2, Lat: 19.4, Lon: -99.1},
		{Name: "Bahnhofstrasse 1", Type: "address", Country: "CH", Locality: "Zürich", Importance: 0.1, Lat: 47.37, Lon: 8.54},
		{Name: "Brazzaville", Type: "city", Country: "CG", Importance: 1.0, Lat: -4.27, Lon: 15.27},
	})
	for q, want := range map[string]string{
		"paris france":                    "Paris, FR",
		"Paris, Frankreich":               "Paris, FR",
		"new mexico":                      "New Mexico, US",
		"bahnhofstrasse 1 zürich schweiz": "Bahnhofstrasse 1, CH",
	} {
		res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: q, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) == 0 || res[0].Name+", "+res[0].Country != want {
			t.Errorf("query %q: top = %+v, want %s", q, res, want)
		}
	}
	if rest, cc := splitCountry("brazzaville congo"); cc != "" {
		t.Errorf("ambiguous country name split to (%q, %q)", rest, cc)
	}
	if rest, cc := splitCountry("france"); cc != "" {
		t.Errorf("bare country name split to (%q, %q)", rest, cc)
	}
}

// A whole word naming a category reaches features of that category whatever
// their name, ranks them above rows that only carry the word in their name,
// and stays off cat otherwise ("place" is not "place of worship").
func TestSearchCategoryWords(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Bibliothekstrasse", Type: "street", Lat: 47.27, Lon: 8.64, Importance: 0.18, Locality: "Meilen"},
		{Name: "Café Bibliothek", Type: "poi", Lat: 47.27, Lon: 8.64, Importance: 0.2, Locality: "Meilen", Cat: "cafe"},
		{Name: "Gemeindebibliothek Meilen", Type: "poi", Lat: 47.27, Lon: 8.645, Importance: 0.2, Locality: "Meilen", Cat: "library", OSM: "w1"},
		{Name: "Schulhaus Just", Type: "poi", Lat: 47.27, Lon: 8.654, Importance: 0.2, Locality: "Meilen", Cat: "school", OSM: "w2"},
		{Name: "St. Martin", Type: "poi", Lat: 47.27, Lon: 8.65, Importance: 0.2, Locality: "Meilen", Cat: "placeofworship"},
		{Name: "Vitaparcours", Type: "poi", Lat: 47.27, Lon: 8.66, Importance: 0.2, Locality: "Meilen", Cat: "fitnessstation"},
		{Name: "Bibliothek Zürich", Type: "poi", Lat: 47.37, Lon: 8.54, Importance: 0.2, Locality: "Zürich", Cat: "library"},
	})
	idx := NewIndex(db)
	if !idx.hasCat {
		t.Fatal("cat column not detected")
	}
	top := func(q string, bbox *[4]float64) []Feature {
		res, err := Search(context.Background(), idx, SearchQuery{Text: q, Limit: 10, BBox: bbox})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for _, q := range []string{"bibliothek meilen", "library meilen", "bibliotheque meilen"} {
		if res := top(q, nil); len(res) == 0 || res[0].OSM != "w1" {
			t.Errorf("%s: top = %v, want the library first", q, res)
		}
	}
	if res := top("schule meilen", nil); len(res) != 1 || res[0].OSM != "w2" {
		t.Errorf("schule meilen = %v, want Schulhaus Just only", res)
	}
	if res := top("schule", &[4]float64{8.62, 47.25, 8.68, 47.29}); len(res) != 1 || res[0].OSM != "w2" {
		t.Errorf("schule in a Meilen bbox = %v, want Schulhaus Just", res)
	}
	if got := category(map[string]string{"leisure": "fitness_station", "amenity": "restaurant;cafe"}); got != "restaurant cafe fitnessstation" {
		t.Errorf("category = %q", got)
	}
	if res := top("bahnhof meilen", nil); len(res) != 0 {
		t.Errorf("station must not hit a fitnessstation: %v", res)
	}
	if res := top("place", nil); len(res) != 0 {
		t.Errorf("plain words must not search cat: place = %v", res)
	}
	if res := top("kirche meilen", nil); len(res) != 1 || res[0].Name != "St. Martin" {
		t.Errorf("kirche meilen = %v, want St. Martin", res)
	}
	// The boost alone: two rows, so bm25 is flat and only catBoost lifts the
	// library over the more important café that has the word in its name.
	boost := NewIndex(indexOf(t, []Feature{
		{Name: "Café Bibliothek", Type: "poi", Lat: 47.27, Lon: 8.64, Importance: 0.3, Locality: "Meilen", Cat: "cafe"},
		{Name: "Gemeindebibliothek Meilen", Type: "poi", Lat: 47.27, Lon: 8.645, Importance: 0.2, Locality: "Meilen", Cat: "library", OSM: "w1"},
	}))
	if res, err := Search(context.Background(), boost, SearchQuery{Text: "bibliothek", Limit: 5}); err != nil || len(res) != 2 || res[0].OSM != "w1" {
		t.Errorf("bibliothek: %v (%v), want the library ahead of Café Bibliothek", res, err)
	}
	// Without the cat column the expression is the old one, word for word.
	if got, want := ftsQueryOpt("bibliothek meilen", true, false), `"bibliothek"* AND "meilen"*`; got != want {
		t.Errorf("no-cat query = %s, want %s", got, want)
	}
}
