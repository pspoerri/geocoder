package main

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func way(pts ...[2]float64) []byte {
	var p [][2]int64
	for _, q := range pts {
		p = append(p, [2]int64{fix(q[0]), fix(q[1])})
	}
	return encodePts(p)
}

// Two unit squares sharing the edge x=1 (the left one with a hole), plus a
// square across the antimeridian, all as loose ways the way OSM has them.
func TestBoundaryChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(boundarySchema); err != nil {
		t.Fatal(err)
	}
	ways := map[int64][]byte{
		1: way([2]float64{1, 0}, [2]float64{0, 0}, [2]float64{0, 1}, [2]float64{1, 1}),                                       // left, open at x=1
		2: way([2]float64{1, 1}, [2]float64{1, 0.5}, [2]float64{1, 0}),                                                       // shared edge, vertex at y=0.5
		3: way([2]float64{1, 0}, [2]float64{2, 0}, [2]float64{2, 1}, [2]float64{1, 1}),                                       // right, open at x=1
		4: way([2]float64{0.4, 0.4}, [2]float64{0.6, 0.4}, [2]float64{0.6, 0.6}, [2]float64{0.4, 0.6}, [2]float64{0.4, 0.4}), // hole
		5: way([2]float64{179, 0}, [2]float64{-179, 0}, [2]float64{-179, 1}, [2]float64{179, 1}, [2]float64{179, 0}),
		6: way([2]float64{-10, -10}, [2]float64{10, -10}, [2]float64{10, 10}, [2]float64{-10, 10}, [2]float64{-10, -10}),
	}
	for id, pts := range ways {
		db.Exec(`INSERT INTO ways VALUES(?, ?)`, id, pts)
	}
	area := func(id int64, level int, name, iso string, box [4]float64, ws ...int64) {
		db.Exec(`INSERT INTO areas(id, level, name, names, wikidata, iso) VALUES(?,?,?,'','',?)`, id, level, name, iso)
		db.Exec(`INSERT INTO area_box VALUES(?,?,?,?,?)`, id, box[0], box[1], box[2], box[3])
		for _, w := range ws {
			db.Exec(`INSERT INTO area_ways VALUES(?,?,?,?)`, id, w, fix(box[0]), fix(box[1]))
		}
	}
	area(10, 8, "Left", "", [4]float64{0, 1, 0, 1}, 1, 2, 4)
	area(11, 8, "Right", "", [4]float64{0, 1, 1, 2}, 2, 3)
	area(12, 2, "Land", "ll", [4]float64{-10, 10, -10, 10}, 6)
	area(13, 2, "Seam", "SM", [4]float64{0, 1, 179, 181}, 5)
	db.Close()

	b, err := openBoundaries(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.db.Close()
	b.db.SetMaxOpenConns(1)
	g, err := b.polygon(t.Context(), 12, 5_000_000)
	if err != nil || len(g.Geometry.Coordinates) != 1 || len(g.Geometry.Coordinates[0][0]) != 5 {
		t.Fatalf("oversimplified single-way boundary: %+v (%v)", g, err)
	}
	for _, c := range []struct {
		lat, lon  float64
		want, iso string
	}{
		{0.2, 0.2, "Left,Land", "LL"},
		{0.5, 0.5, "Land", "LL"},      // in the hole; ray also runs through the vertex at (1, 0.5)
		{0.5, 0.2, "Left,Land", "LL"}, // ray crosses the hole and that vertex
		{0.5, 1.5, "Right,Land", "LL"},
		{0.5, 3, "Land", "LL"},
		{20, 20, "", ""},
		{0.5, 179.5, "Seam", "SM"},
		{0.5, -179.5, "Seam", "SM"},
		{0.5, 178, "", ""},
		{0.5, -178, "", ""},
	} {
		chain, isos, err := b.chain(t.Context(), c.lat, c.lon, "", "")
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for i, a := range chain {
			if i > 0 {
				got += ","
			}
			got += a.Name
		}
		iso := strings.Join(isos, ",")
		if got != c.want || iso != c.iso {
			t.Errorf("(%v, %v): chain %q iso %q, want %q %q", c.lat, c.lon, got, iso, c.want, c.iso)
		}
	}
}

func TestBoundaryEnrichmentDeadline(t *testing.T) {
	db := indexOf(t, nil)
	if _, err := db.Exec(boundarySchema); err != nil {
		t.Fatal(err)
	}
	old := bounds
	bounds = &boundaries{db: db}
	defer func() { bounds = old }()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Hold the pool's only connection beyond the request budget. Release
	// it even if a regression leaves the lookup waiting without a context.
	timer := time.AfterFunc(2*time.Second, func() { conn.Close() })
	defer timer.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	f := Feature{Type: "city", Timezone: "Europe/Zurich"}
	if err := present(ctx, &f, ""); !errors.Is(err, context.DeadlineExceeded) || db.Stats().InUse != 1 {
		t.Fatalf("enrichment should time out while the connection is held, got %v", err)
	}
}

func TestContinent(t *testing.T) {
	for _, c := range [][3]string{
		{"Asia/Vladivostok", "RU", "Asia"}, {"America/Cayenne", "GF", "South America"},
		{"America/New_York", "US", "North America"}, {"Europe/Zurich", "CH", "Europe"},
		{"Atlantic/Reykjavik", "IS", "Europe"}, {"Indian/Antananarivo", "MG", "Africa"}, {"Etc/GMT+9", "", ""},
	} {
		if got := continent(c[0], c[1]); got != c[2] {
			t.Errorf("continent(%s, %s) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestPresentPostcode(t *testing.T) {
	tzCountry = zoneCountry()
	f := Feature{Name: "8001", Type: "postcode", Locality: "Zürich", Country: "CH", Timezone: "Europe/Zurich"}
	if err := present(t.Context(), &f, ""); err != nil {
		t.Fatal(err)
	}
	if f.Name != "Zürich" || f.Postcode != "8001" || f.PlaceName != "8001 Zürich, CH" {
		t.Errorf("got name %q postcode %q label %q", f.Name, f.Postcode, f.PlaceName)
	}
}

// A square cut into two ways, with a hole and an island in the hole, plus a
// separate square: two polygons out, the first with one hole, the island a
// polygon of its own.
func TestPolygons(t *testing.T) {
	sq := func(x0, y0, x1, y1 float64) []pt {
		return []pt{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}, {x0, y0}}
	}
	outer := sq(0, 0, 10, 10)
	ways := [][]pt{outer[:3], reversed(outer[2:]), sq(2, 2, 8, 8), sq(4, 4, 6, 6), sq(20, 0, 21, 1)}
	polys := polygons(stitch(ways))
	if len(polys) != 3 {
		t.Fatalf("got %d polygons, want 3", len(polys))
	}
	if len(polys[0]) != 2 || len(polys[1]) != 1 || len(polys[2]) != 1 {
		t.Errorf("rings per polygon: %d %d %d, want 2 1 1", len(polys[0]), len(polys[1]), len(polys[2]))
	}
	if signedArea(polys[0][0]) <= 0 || signedArea(polys[0][1]) >= 0 {
		t.Errorf("winding: exterior must be counter-clockwise, hole clockwise")
	}
	if got := stitch([][]pt{outer[:3]}); len(got) != 0 {
		t.Errorf("an open way must not become a ring: %v", got)
	}
	line := []pt{{0, 0}, {1, 0.00001}, {2, 0}, {3, 1}, {4, 0}}
	if got := simplifyLine(line, 0.001); len(got) != 4 || got[0] != line[0] || got[3] != line[4] {
		t.Errorf("simplify kept %v, want the ends and the two real corners", got)
	}
}

func TestCityBeforeState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(boundarySchema); err != nil {
		t.Fatal(err)
	}
	db.Exec(`INSERT INTO ways VALUES(1, ?)`, way([2]float64{0, 0}, [2]float64{2, 0}, [2]float64{2, 2}, [2]float64{0, 2}, [2]float64{0, 0}))
	db.Exec(`INSERT INTO areas(id, level, name, names, wikidata, iso) VALUES(20, 4, 'York', '', '', '')`)
	db.Exec(`INSERT INTO area_box VALUES(20, 0, 2, 0, 2)`)
	db.Exec(`INSERT INTO area_ways VALUES(20, 1, ?, ?)`, fix(0), fix(2))
	db.Close()
	if bounds, err = openBoundaries(path, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { bounds = nil }()
	exact := []Feature{
		{Name: "York", Type: "state", Country: "US", OSM: "r20", Lat: 1, Lon: 1},
		{Name: "York", Type: "city", Country: "US", OSM: "n1", Lat: 5, Lon: 5}, // namesake outside the state
		{Name: "York", Type: "city", Country: "CU", OSM: "n2", Lat: 1, Lon: 1},
		{Name: "York", Type: "city", Country: "US", OSM: "n3", Lat: 1.5, Lon: 1.5},
	}
	cityBeforeState(t.Context(), exact)
	var got []string
	for _, f := range exact {
		got = append(got, f.OSM)
	}
	if strings.Join(got, " ") != "n3 r20 n1 n2" {
		t.Errorf("order = %v, want the city inside the state first, then the state", got)
	}
}
