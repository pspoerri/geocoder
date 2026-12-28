package main

import (
	"context"
	"testing"
)

func TestAddressFeature(t *testing.T) {
	tags := map[string]string{
		"addr:housenumber": "12", "addr:street": "Bahnhofstrasse",
		"addr:city": "Zürich", "addr:postcode": "8001",
	}
	f, ok := addressFeature(tags, 47.37, 8.54)
	if !ok || f.Type != "address" || f.Name != "Bahnhofstrasse 12" {
		t.Fatalf("addressFeature = %+v, ok=%v", f, ok)
	}
	if f.Locality != "Zürich" || f.Alt != "8001" {
		t.Fatalf("locality/postcode wrong: %+v", f)
	}
	// A house number with no street is not an address.
	if _, ok := addressFeature(map[string]string{"addr:housenumber": "5"}, 0, 0); ok {
		t.Fatal("should skip when addr:street is missing")
	}
}

func TestSearchPunctuatedAddress(t *testing.T) {
	db := NewIndex(indexOf(t, []Feature{
		{Name: "Bahnhofstrasse 110", Type: "address", Locality: "Zürich", Alt: "80010"},
		{Name: "Bahnhofstrasse 1", Type: "address", Locality: "Zürich", Alt: "8001"},
	}))
	for _, q := range []string{"Bahnhofstrasse 1, Zürich", "Bahnhofstrasse 1,Zürich", "Bahnhofstrasse (1) Zürich", "8001, Zürich"} {
		got, err := Search(t.Context(), db, SearchQuery{Text: q})
		if err != nil || len(got) != 1 || got[0].Name != "Bahnhofstrasse 1" {
			t.Errorf("%q = %+v, %v, want only Bahnhofstrasse 1", q, got, err)
		}
	}
}

func TestSearchAddress(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Full address query: the address has all three tokens; the bare street
	// lacks "12", so AND-matching makes the address win.
	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "bahnhofstrasse 12 zürich", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 || res[0].Type != "address" || res[0].Name != "Bahnhofstrasse 12" {
		t.Fatalf("address query = %+v, want Bahnhofstrasse 12", res)
	}

	// Postcode is searchable via the alt column (alt isn't returned in results,
	// so matching the row by name is the proof the postcode token hit).
	res, err = Search(context.Background(), NewIndex(db), SearchQuery{Text: "8001", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 || res[0].Name != "Bahnhofstrasse 12" {
		t.Fatalf("postcode query = %+v, want the 8001 address", res)
	}
}

// A "<address> <big city>" query matches even though the address's displayed
// locality is a borough — the nearest city ("London") was folded into alt at
// build time (see addCity / placeGrid.nearest).
func TestSearchAddressNearestCity(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	res, err := Search(context.Background(), NewIndex(db), SearchQuery{Text: "10 downing street london", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 || res[0].Name != "Downing Street 10" {
		t.Fatalf("london address query = %+v, want Downing Street 10", res)
	}
}
