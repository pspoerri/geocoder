package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func sampleFeatures() []Feature {
	return []Feature{
		{Name: "Zürich", Type: "city", Lat: 47.3769, Lon: 8.5417, Importance: 0.95, Country: "CH", Locality: "Zürich"},
		{Name: "Bahnhofstrasse", Type: "street", Lat: 47.371, Lon: 8.539, Importance: 0.18, Country: "CH", Locality: "Zürich"},
		{Name: "Zermatt", Type: "village", Lat: 46.0207, Lon: 7.7491, Importance: 0.5, Country: "CH", Locality: "Zermatt"},
		{Name: "東京都", Type: "city", Lat: 35.68, Lon: 139.76, Importance: 1.2, Country: "JP", Alt: "Tokyo", Names: map[string]string{"en": "Tokyo", "de": "Tokio"}},
		{Name: "Some Cafe", Type: "poi", Lat: 47.3771, Lon: 8.5421, Importance: 0.2, Country: "CH", Locality: "Zürich"},
		{Name: "Bahnhofstrasse 12", Type: "address", Lat: 47.3705, Lon: 8.5385, Importance: 0.1, Country: "CH", Locality: "Zürich", Alt: "8001"},
		// Locality is the borough (Westminster); "London" rides in alt via addCity.
		{Name: "Downing Street 10", Type: "address", Lat: 51.5034, Lon: -0.1276, Importance: 0.1, Country: "GB", Locality: "Westminster", Alt: "London SW1A"},
	}
}

func newTestIndex(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sqlite")
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, sampleFeatures()); err != nil {
		t.Fatal(err)
	}
	if err := PopulateFTS(db); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestIndexRoundTrip(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var n int
	if err := db.QueryRow(`SELECT count(*) FROM features_fts WHERE features_fts MATCH '"zurich"*'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("expected diacritics-folded match for 'zurich' against 'Zürich'")
	}

	// Localized names survive the JSON column roundtrip, and name_en is derived.
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "tokyo", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("no result for 'tokyo'")
	}
	if res[0].NameEn != "Tokyo" || res[0].Names["de"] != "Tokio" {
		t.Fatalf("got name_en=%q names=%v, want Tokyo + de:Tokio", res[0].NameEn, res[0].Names)
	}
}

func TestOpenReadOnlyIndex(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenReadOnlyIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO features(name,type,lat,lon,importance) VALUES('x','poi',0,0,0)`); err == nil {
		t.Fatal("read-only index accepted a write")
	}
}

func TestOpenReadOnlyIndexRejectsMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	if db, err := OpenReadOnlyIndex(path); err == nil {
		db.Close()
		t.Fatal("missing index unexpectedly opened")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing index was created: %v", err)
	}
}
