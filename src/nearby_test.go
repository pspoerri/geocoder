package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestNearbyRefillsAfterFiltering(t *testing.T) {
	raw := indexOf(t, []Feature{
		{Name: "One", OSM: "n1", Type: "village", Importance: .9},
		{Name: "Two", OSM: "n2", Type: "village", Importance: .8},
		{Name: "Three", OSM: "n3", Type: "village", Importance: .7},
		{Name: "Four", OSM: "n4", Type: "village", Importance: .6},
		{Name: "Four", OSM: "n5", Type: "village", Importance: .6},
		{Name: "Four", OSM: "n6", Type: "village", Importance: .6},
		{Name: "Five", OSM: "n7", Type: "village", Importance: .5},
	})
	if err := CreateAttributeIndexes(raw); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*Index{{DB: raw, hasOSM: true}, NewIndex(raw)} {
		for _, limit := range []int{1, 2} {
			got, err := Nearby(t.Context(), db, 0, 0, 10, .3, []string{"village"}, limit, "n1", "n2", "n3")
			if err != nil || len(got) != limit || got[0].OSM != "n4" || limit == 2 && got[1].OSM != "n7" {
				t.Errorf("fast=%t limit=%d: got %+v (%v)", db.typeIdx, limit, got, err)
			}
		}
	}
}

func TestNearbyDistanceAndWrap(t *testing.T) {
	raw := indexOf(t, []Feature{
		{Name: "Here", Lon: 179.999, Importance: .9},
		{Name: "Across", Lon: -179.999, Importance: .7},
		{Name: "Outside", Lon: 179.999, Lat: .009, Importance: .6}, // 1000.755 m
		{Name: "Polar", Lat: 89.999, Lon: -90, Importance: .7},
	})
	if err := CreateAttributeIndexes(raw); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*Index{{DB: raw}, NewIndex(raw)} {
		got, err := Nearby(t.Context(), db, 0, 179.999, 1, .3, nil, 5)
		if err != nil || len(got) != 2 || got[0].Name != "Here" || got[1].Name != "Across" || *got[1].DistanceM != 222 {
			t.Fatalf("fast=%t: got %+v (%v)", db.notable, got, err)
		}
		b, err := json.Marshal(got[0])
		var row map[string]any
		if err != nil || json.Unmarshal(b, &row) != nil || row["distance_m"] != 0.0 {
			t.Errorf("want explicit zero distance, got %s", b)
		}
		got, err = Nearby(t.Context(), db, 89.999, 0, 1, .3, nil, 5)
		if err != nil || len(got) != 1 || got[0].Name != "Polar" {
			t.Errorf("polar window: got %+v (%v)", got, err)
		}
	}
}

// The Zermatt use case: nearby returns the surrounding villages and the
// Matterhorn (prominent, 8.5 km out), not the bench and street next door.
func TestNearby(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nb.sqlite")
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, []Feature{
		{Name: "Zermatt", Type: "village", Lat: 46.0207, Lon: 7.7491, Importance: 0.5},
		{Name: "Matterhorn", Type: "poi", Lat: 45.9766, Lon: 7.6585, Importance: 0.9},
		{Name: "Täsch", Type: "village", Lat: 46.0670, Lon: 7.7780, Importance: 0.45},
		{Name: "Some Bench", Type: "poi", Lat: 46.0210, Lon: 7.7500, Importance: 0.2},
		{Name: "Bahnhofstrasse", Type: "street", Lat: 46.0220, Lon: 7.7480, Importance: 0.18},
		{Name: "Bern", Type: "city", Lat: 46.9480, Lon: 7.4470, Importance: 0.8}, // ~110 km away
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}

	res, err := Nearby(context.Background(), NewIndex(db), 46.0207, 7.7491, 10, 0.3, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Feature{}
	for _, f := range res {
		got[f.Name] = f
	}
	for _, want := range []string{"Zermatt", "Matterhorn", "Täsch"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("missing %s in %v", want, res)
		}
	}
	for _, not := range []string{"Some Bench", "Bahnhofstrasse", "Bern"} {
		if _, ok := got[not]; ok {
			t.Fatalf("unexpected %s in results", not)
		}
	}
	// Prominence beats raw distance: the Matterhorn ranks first.
	if res[0].Name != "Matterhorn" {
		t.Fatalf("first = %s, want Matterhorn", res[0].Name)
	}
	if d := got["Matterhorn"].DistanceM; d == nil || *d < 8000 || *d > 9200 {
		t.Fatalf("Matterhorn distance_m = %v, want ~8.5 km", d)
	}

	// Type filter: villages only.
	res, err = Nearby(context.Background(), NewIndex(db), 46.0207, 7.7491, 10, 0.3, []string{"village"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("village-only = %v, want Zermatt + Täsch", res)
	}

	// Tight radius excludes both neighbours.
	res, err = Nearby(context.Background(), NewIndex(db), 46.0207, 7.7491, 3, 0.3, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Name != "Zermatt" {
		t.Fatalf("3 km radius = %v, want only Zermatt", res)
	}

	// min_importance 0 lets the bench and street through.
	res, err = Nearby(context.Background(), NewIndex(db), 46.0207, 7.7491, 10, 0, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 5 {
		t.Fatalf("floor 0 = %d results, want 5", len(res))
	}
}

// ?exclude= drops rows by stable OSM id — so "around Zermatt" queried at
// Zermatt's own coordinates doesn't lead with Zermatt itself.
func TestNearbyExclude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nbx.sqlite")
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, []Feature{
		{Name: "Zermatt", Type: "village", Lat: 46.0207, Lon: 7.7491, Importance: 0.5, OSM: "n1"},
		{Name: "Matterhorn", Type: "poi", Lat: 45.9766, Lon: 7.6585, Importance: 0.9, OSM: "n2"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	res, err := Nearby(context.Background(), NewIndex(db), 46.0207, 7.7491, 10, 0.3, nil, 10, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].OSM != "n2" {
		t.Fatalf("want only the Matterhorn (n1 excluded, osm ids round-tripped), got %v", res)
	}
}

// Untyped /nearby lists places and landmarks, not the district the point is in.
func TestNearbySkipsAdminAreas(t *testing.T) {
	raw, err := OpenIndex(filepath.Join(t.TempDir(), "adm.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := CreateSchema(raw); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(raw, []Feature{
		{Name: "Bezirk Horgen", Type: "county", Lat: 47.26, Lon: 8.6, Importance: 0.9},
		{Name: "Horgen", Type: "town", Lat: 47.26, Lon: 8.6, Importance: 0.6},
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(raw); err != nil {
		t.Fatal(err)
	}
	db := NewIndex(raw)
	if res, err := Nearby(context.Background(), db, 47.26, 8.6, 10, 0.3, nil, 10); err != nil || len(res) != 1 || res[0].Name != "Horgen" {
		t.Fatalf("untyped nearby = %+v, %v; want only Horgen", res, err)
	}
	if res, err := Nearby(context.Background(), db, 47.26, 8.6, 10, 0.3, []string{"county"}, 10); err != nil || len(res) != 1 || res[0].Name != "Bezirk Horgen" {
		t.Fatalf("typed nearby = %+v, %v; want Bezirk Horgen", res, err)
	}
}
