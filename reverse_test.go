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
