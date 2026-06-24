package main

import (
	"path/filepath"
	"testing"
)

func TestReverseNearest(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Right on Zürich's centroid → nearest feature is Zürich itself.
	f, err := Reverse(db, 47.377, 8.542)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Zürich" {
		t.Fatalf("got %+v, want Zürich", f)
	}

	// Near Zermatt → Zermatt.
	f, err = Reverse(db, 46.02, 7.75)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Zermatt" {
		t.Fatalf("got %+v, want Zermatt", f)
	}

	// Mid-Atlantic → nothing within ~5°.
	f, err = Reverse(db, 30.0, -40.0)
	if err != nil {
		t.Fatal(err)
	}
	if f != nil {
		t.Fatalf("expected no feature in open ocean, got %+v", f)
	}
}

// Reverse should answer "where am I" with a place/street, not a micro-POI that
// happens to be a few metres closer.
func TestReversePrefersPlaceOverPOI(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Standing right on "Some Cafe" (a POI); the city centroid is nearby.
	f, err := Reverse(db, 47.3771, 8.5421)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Type == "poi" {
		t.Fatalf("got %+v, want a non-POI (place/street)", f)
	}
}

// A prominent landmark (high importance) should win a reverse lookup even when
// a mundane feature is a little closer — so reverse-searching the Eiffel Tower
// returns the tower, not the street at its base.
func TestReverseImportancePullsLandmark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lm.sqlite")
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CreateSchema(db); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(db, []Feature{
		{Name: "Rue Random", Type: "street", Lat: 48.8580, Lon: 2.2940, Importance: 0.18},
		{Name: "Eiffel Tower", Type: "poi", Lat: 48.8584, Lon: 2.2945, Importance: 1.0}, // ~60 m away
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	// Query sits exactly on the street; the tower is farther but far more prominent.
	f, err := Reverse(db, 48.8580, 2.2940)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Eiffel Tower" {
		t.Fatalf("got %+v, want Eiffel Tower", f)
	}
}

func TestPlaceGridNearest(t *testing.T) {
	g := newPlaceGrid(0.1)
	g.add("Zürich", 47.37, 8.54, true)
	g.add("Bern", 46.95, 7.45, true)
	if got, _ := g.nearest(47.371, 8.541); got != "Zürich" {
		t.Fatalf("nearest = %q, want Zürich", got)
	}
	if got, _ := g.nearest(46.95, 7.44); got != "Bern" {
		t.Fatalf("nearest = %q, want Bern", got)
	}
	if got, _ := g.nearest(0, 0); got != "" {
		t.Fatalf("nearest in empty area = %q, want empty", got)
	}
}

// nearest also surfaces the nearest city/town, even when a smaller settlement
// (a borough) is the closest place — so "10 downing street london" can match
// "London" though the displayed locality is the nearer suburb.
func TestPlaceGridNearestCity(t *testing.T) {
	g := newPlaceGrid(0.1)
	g.add("London", 51.5074, -0.1278, true)       // place=city
	g.add("Westminster", 51.5030, -0.1280, false) // borough, closer to Downing St
	loc, city := g.nearest(51.5034, -0.1276)
	if loc != "Westminster" {
		t.Fatalf("nearest place = %q, want the closer Westminster", loc)
	}
	if city != "London" {
		t.Fatalf("nearest city = %q, want London", city)
	}
}
