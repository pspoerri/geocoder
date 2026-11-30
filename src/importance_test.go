package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The Nominatim file is tab-delimited with a header:
//
//	language	type	title	importance	wikidata_id
const sampleImportanceTSV = "language\ttype\ttitle\timportance\twikidata_id\n" +
	"en\ta\tEiffel_Tower\t0.78\tQ243\n" +
	"fr\ta\tTour_Eiffel\t0.81\tQ243\n" + // same QID, higher score → wins
	"en\ta\tNo_Wikidata\t0.99\t\n" + // empty wikidata → skipped
	"en\ta\tReplica\t0.40\tQ999\n"

func writeTSV(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "imp.tsv")
	if err := os.WriteFile(p, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadWikidataImportanceMaxPerQID(t *testing.T) {
	db, err := OpenIndex(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := LoadWikidataImportance(db, writeTSV(t, sampleImportanceTSV)); err != nil {
		t.Fatal(err)
	}

	var imp float64
	if err := db.QueryRow(`SELECT importance FROM wikidata_importance WHERE qid='Q243'`).Scan(&imp); err != nil {
		t.Fatal(err)
	}
	if imp != 0.81 {
		t.Fatalf("Q243 importance = %v, want 0.81 (max across languages)", imp)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM wikidata_importance`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 { // Q243, Q999 — the empty-wikidata and header rows are skipped
		t.Fatalf("rows = %d, want 2 (header + empty-wikidata row skipped)", n)
	}
}

// The core of the prominence feature: a world landmark and a same-named replica
// share a name and a flat heuristic importance; only the Wikidata join can tell
// them apart. After ApplyImportance the real Eiffel Tower must rank first.
func TestApplyImportanceRanksLandmarkOverReplica(t *testing.T) {
	db, err := OpenIndex(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	feats := []Feature{
		{Name: "Eiffel Tower", Type: "poi", Lat: 48.8584, Lon: 2.2945, Importance: 0.3, Wikidata: "Q243"},
		{Name: "Eiffel Tower", Type: "poi", Lat: 36.1126, Lon: -115.1745, Importance: 0.3, Wikidata: "Q999"}, // Las Vegas replica
	}
	if err := InsertFeatures(db, feats); err != nil {
		t.Fatal(err)
	}
	if err := LoadWikidataImportance(db, writeTSV(t, sampleImportanceTSV)); err != nil {
		t.Fatal(err)
	}
	if err := ApplyImportance(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateFTS(db); err != nil {
		t.Fatal(err)
	}

	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "eiffel tower", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 2 {
		t.Fatalf("want both towers, got %d results", len(res))
	}
	if res[0].Lat != 48.8584 {
		t.Fatalf("top result at lat %v, want the real Paris Eiffel Tower (48.8584)", res[0].Lat)
	}
	if res[0].Importance < 0.7 {
		t.Fatalf("real tower importance = %v, want lifted to ~0.81", res[0].Importance)
	}
	if res[1].Importance >= res[0].Importance {
		t.Fatalf("replica importance %v should stay below landmark %v", res[1].Importance, res[0].Importance)
	}

	// The lookup table is build-time only; ApplyImportance drops it so the
	// shipped index doesn't carry ~17M unused rows.
	if _, err := db.Exec(`SELECT 1 FROM wikidata_importance LIMIT 1`); err == nil {
		t.Fatal("wikidata_importance should be dropped after ApplyImportance")
	}
}

// The article bump applies to measured importance too: a village with a stub
// article must not outrank a famous peak of the same name (the Rigi case).
func TestApplyImportanceLandmarkBeatsVillageWithArticle(t *testing.T) {
	db, err := OpenIndex(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, []Feature{
		{Name: "Rigi", Type: "village", Importance: importance("village", 0), Wikidata: "Q24631213"},
		{Name: "Rigi", Type: "peak", Importance: importance("peak", 0), Wikidata: "Q15291"},
		{Name: "Rigi", Type: "village", Importance: importance("village", 0), Wikidata: "Q1"}, // QID without article
	}); err != nil {
		t.Fatal(err)
	}
	tsv := "language\ttype\ttitle\timportance\twikidata_id\n" +
		"id\ta\tRigi_(desa)\t0.21\tQ24631213\n" +
		"de\ta\tRigi\t0.4765\tQ15291\n"
	if err := LoadWikidataImportance(db, writeTSV(t, tsv)); err != nil {
		t.Fatal(err)
	}
	if err := ApplyImportance(db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT type, wikidata, importance FROM features ORDER BY importance DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var typ, qid string
		var imp float64
		if err := rows.Scan(&typ, &qid, &imp); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %.4f", typ, qid, imp))
	}
	want := []string{"peak Q15291 0.5765", "village Q24631213 0.5500", "village Q1 0.4500"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}
