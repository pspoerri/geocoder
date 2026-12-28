package main

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReverseBeyondFirstWindow(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lat, lon       float64
		inside, winner Feature
	}{
		{"corner", 0, 0,
			Feature{Lat: .0048, Lon: .0048, Importance: .5},
			Feature{Lat: .0051, Importance: .5}},
		{"longitude scale", 60, 0,
			Feature{Lat: 60.004, Importance: .5},
			Feature{Lat: 60, Lon: .006, Importance: .5}},
		{"landmark pull", 0, 0,
			Feature{Lat: .0048, Importance: .2},
			Feature{Lat: .0051, Importance: 1.1}},
		{"dateline east", 0, 179.999,
			Feature{Lat: .004, Lon: 179.999},
			Feature{Lon: -179.999}},
		{"dateline west", 0, -179.999,
			Feature{Lat: .004, Lon: -179.999},
			Feature{Lon: 179.999}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.inside.Name, tc.winner.Name = "inside", "winner"
			tc.inside.Type, tc.winner.Type = "village", "village"
			raw := indexOf(t, []Feature{tc.inside, tc.winner})
			if err := CreateAttributeIndexes(raw); err != nil {
				t.Fatal(err)
			}
			db := NewIndex(raw)
			for _, types := range [][]string{nil, {"village"}} {
				got, err := Reverse(t.Context(), db, tc.lat, tc.lon, types)
				if err != nil || got == nil || got.Name != "winner" {
					t.Errorf("types %v: got %+v (%v)", types, got, err)
				}
			}
		})
	}
}

func TestReverseNearest(t *testing.T) {
	path := newTestIndex(t)
	db, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Right on Zürich's centroid → nearest feature is Zürich itself.
	f, err := Reverse(context.Background(), NewIndex(db), 47.377, 8.542, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Zürich" {
		t.Fatalf("got %+v, want Zürich", f)
	}

	// Near Zermatt → Zermatt.
	f, err = Reverse(context.Background(), NewIndex(db), 46.02, 7.75, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Zermatt" {
		t.Fatalf("got %+v, want Zermatt", f)
	}

	// Mid-Atlantic → nothing within ~5°.
	f, err = Reverse(context.Background(), NewIndex(db), 30.0, -40.0, nil)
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
	f, err := Reverse(context.Background(), NewIndex(db), 47.3771, 8.5421, nil)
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
	f, err := Reverse(context.Background(), NewIndex(db), 48.8580, 2.2940, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Eiffel Tower" {
		t.Fatalf("got %+v, want Eiffel Tower", f)
	}
}

// ?type= restricts reverse candidates: standing on the Eiffel Tower (a POI
// that normally wins on importance) with type=street must return the street.
func TestReverseTypeFilter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tf.sqlite")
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
		{Name: "Eiffel Tower", Type: "poi", Lat: 48.8584, Lon: 2.2945, Importance: 1.0},
		{Name: "Paris", Type: "city", Lat: 48.8566, Lon: 2.3522, Importance: 0.9},
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(db); err != nil {
		t.Fatal(err)
	}
	f, err := Reverse(context.Background(), NewIndex(db), 48.8584, 2.2945, []string{"street"})
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Rue Random" {
		t.Fatalf("got %+v, want Rue Random", f)
	}
	// Multiple types: the city wins over the street.
	f, err = Reverse(context.Background(), NewIndex(db), 48.8584, 2.2945, []string{"city", "town"})
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || f.Name != "Paris" {
		t.Fatalf("got %+v, want Paris", f)
	}
	// A type that matches nothing anywhere → nil, not an error.
	f, err = Reverse(context.Background(), NewIndex(db), 48.8584, 2.2945, []string{"volcano"})
	if err != nil {
		t.Fatal(err)
	}
	if f != nil {
		t.Fatalf("got %+v, want nil", f)
	}
}

func TestSetZoomBBox(t *testing.T) {
	f := Feature{Name: "Obermeilen", Type: "village", Lat: 47.27, Lon: 8.64}
	f.setZoomBBox()
	if f.Zoom != 13 {
		t.Fatalf("zoom = %d, want 13", f.Zoom)
	}
	b := f.BBox
	if b == nil || b[0] >= f.Lon || b[2] <= f.Lon || b[1] >= f.Lat || b[3] <= f.Lat {
		t.Fatalf("bbox %v does not contain the point", b)
	}
	g := Feature{Type: "address"}
	g.setZoomBBox()
	if g.Zoom != 17 {
		t.Fatalf("address zoom = %d, want 17", g.Zoom)
	}
	// Unknown type falls back to a sane default.
	u := Feature{Type: "mystery"}
	u.setZoomBBox()
	if u.Zoom != 15 {
		t.Fatalf("unknown-type zoom = %d, want 15", u.Zoom)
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

// The btree fast paths (typed reverse, prominent/typed nearby) must return
// exactly what the rtree paths return; only the query plan differs.
func TestBtreeFastPathsMatchRtree(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Zürich", Type: "city", Lat: 47.3769, Lon: 8.5417, Importance: 0.95},
		{Name: "Uetliberg", Type: "poi", Lat: 47.3495, Lon: 8.4923, Importance: 0.45},
		{Name: "Adliswil", Type: "town", Lat: 47.3119, Lon: 8.5247, Importance: 0.55},
		{Name: "Some Street", Type: "street", Lat: 47.3770, Lon: 8.5420, Importance: 0.15},
		{Name: "Leimbach", Type: "neighbourhood", Lat: 47.33, Lon: 8.51, Importance: 0.24},
		{Name: "Kiosk", Type: "poi", Lat: 47.378, Lon: 8.54, Importance: 0.2},
		{Name: "Far City", Type: "city", Lat: 40.0, Lon: -3.0, Importance: 0.9},
	})
	slow := &Index{DB: db} // flags off → rtree paths
	if err := CreateAttributeIndexes(db); err != nil {
		t.Fatal(err)
	}
	fast := NewIndex(db)
	if !fast.typeIdx || !fast.notable {
		t.Fatalf("NewIndex did not detect the attribute indexes: %+v", fast)
	}

	ctx := context.Background()
	for _, types := range [][]string{{"city", "town"}, {"street"}, {"volcano"}} {
		a, err := Reverse(ctx, slow, 47.3769, 8.5417, types)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Reverse(ctx, fast, 47.3769, 8.5417, types)
		if err != nil {
			t.Fatal(err)
		}
		if (a == nil) != (b == nil) || (a != nil && a.Name != b.Name) {
			t.Fatalf("typed reverse %v: rtree=%+v btree=%+v", types, a, b)
		}
	}

	cases := []struct {
		minImp float64
		types  []string
	}{
		{0.3, nil},              // notable partial index, default floor
		{0.25, nil},             // below the default floor, still on the partial index
		{0.2, nil},              // at the index's exclusive bound → rtree on both
		{0.5, nil},              // floor above the partial index cutoff
		{0.0, []string{"city"}}, // type index
		{0.3, []string{"city", "town", "poi"}},
	}
	for _, c := range cases {
		a, err := Nearby(ctx, slow, 47.3769, 8.5417, 10, c.minImp, c.types, 10)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Nearby(ctx, fast, 47.3769, 8.5417, 10, c.minImp, c.types, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != len(b) {
			t.Fatalf("nearby floor=%v types=%v: rtree %d results, btree %d", c.minImp, c.types, len(a), len(b))
		}
		for i := range a {
			if a[i].Name != b[i].Name || *a[i].DistanceM != *b[i].DistanceM {
				t.Fatalf("nearby floor=%v types=%v row %d: rtree=%+v btree=%+v", c.minImp, c.types, i, a[i], b[i])
			}
		}
	}
}

// Index files built before features_notable carry features_prominent
// (importance >= 0.3) instead; /nearby must keep its fast path on those at the
// default floor and fall back to the rtree — same rows — below it.
func TestNearbyOnOlderProminentIndex(t *testing.T) {
	db := indexOf(t, []Feature{
		{Name: "Zürich", Type: "city", Lat: 47.3769, Lon: 8.5417, Importance: 0.95},
		{Name: "Adliswil", Type: "town", Lat: 47.3119, Lon: 8.5247, Importance: 0.55},
		{Name: "Leimbach", Type: "neighbourhood", Lat: 47.33, Lon: 8.51, Importance: 0.24},
	})
	slow := &Index{DB: db}
	if _, err := db.Exec(`CREATE INDEX features_prominent ON features(lat, lon, importance) WHERE importance >= 0.3`); err != nil {
		t.Fatal(err)
	}
	old := NewIndex(db)
	if !old.promIdx || old.notable {
		t.Fatalf("probe = %+v, want promIdx only", old)
	}
	for floor, want := range map[float64]int{0.3: 2, 0.25: 2, 0.21: 3} {
		a, err := Nearby(context.Background(), slow, 47.3769, 8.5417, 10, floor, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Nearby(context.Background(), old, 47.3769, 8.5417, 10, floor, nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != want || len(b) != want {
			t.Fatalf("floor %v: rtree %d rows, prominent-index file %d rows, want %d", floor, len(a), len(b), want)
		}
	}
}

// An area row sits on an arbitrary point (a district on its seat): untyped
// reverse must still answer with the town, typed reverse can ask for the area.
func TestReverseSkipsAreaTypes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "area.sqlite")
	raw, err := OpenIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := CreateSchema(raw); err != nil {
		t.Fatal(err)
	}
	if err := InsertFeatures(raw, []Feature{
		{Name: "Bezirk Horgen", Type: "county", Lat: 47.26, Lon: 8.6, Importance: 0.9},
		{Name: "Horgen", Type: "town", Lat: 47.2601, Lon: 8.6, Importance: 0.6},
	}); err != nil {
		t.Fatal(err)
	}
	if err := PopulateRtree(raw); err != nil {
		t.Fatal(err)
	}
	db := NewIndex(raw)
	if f, err := Reverse(context.Background(), db, 47.26, 8.6, nil); err != nil || f == nil || f.Name != "Horgen" {
		t.Fatalf("untyped reverse = %+v, %v; want Horgen", f, err)
	}
	if f, err := Reverse(context.Background(), db, 47.26, 8.6, []string{"county"}); err != nil || f == nil || f.Name != "Bezirk Horgen" {
		t.Fatalf("typed reverse = %+v, %v; want Bezirk Horgen", f, err)
	}
}
