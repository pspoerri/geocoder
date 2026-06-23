package main

import "testing"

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

func TestPlaceGridNearest(t *testing.T) {
	g := newPlaceGrid(0.1)
	g.add("Zürich", 47.37, 8.54)
	g.add("Bern", 46.95, 7.45)
	if got := g.nearest(47.371, 8.541); got != "Zürich" {
		t.Fatalf("nearest = %q, want Zürich", got)
	}
	if got := g.nearest(46.95, 7.44); got != "Bern" {
		t.Fatalf("nearest = %q, want Bern", got)
	}
	if got := g.nearest(0, 0); got != "" {
		t.Fatalf("nearest in empty area = %q, want empty", got)
	}
}
