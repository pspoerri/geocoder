package main

import (
	"math"
	"strings"
	"testing"

	"github.com/paulmach/osm"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"place": "city"}, "city"},
		{map[string]string{"highway": "residential"}, "street"},
		{map[string]string{"highway": "motorway_link"}, ""}, // link roads skipped
		{map[string]string{"amenity": "cafe"}, "poi"},
		{map[string]string{"natural": "peak"}, "peak"},
		{map[string]string{"natural": "ridge"}, "ridge"}, // named range (e.g. the Albis)
		{map[string]string{"natural": "arete"}, "ridge"},
		{map[string]string{"natural": "water"}, "water"}, // named lake/reservoir
		{map[string]string{"natural": "volcano"}, "peak"},
		{map[string]string{"natural": "glacier"}, "glacier"},
		{map[string]string{"natural": "saddle"}, "pass"},
		{map[string]string{"mountain_pass": "yes"}, "pass"},
		{map[string]string{"waterway": "waterfall"}, "waterfall"},
		{map[string]string{"waterway": "river"}, ""}, // linear water skipped
		{map[string]string{"place": "island"}, "island"},
		{map[string]string{"place": "square"}, "poi"},
		{map[string]string{"place": "sea"}, "sea"},
		{map[string]string{"place": "ocean"}, "sea"},
		{map[string]string{"place": "continent"}, "continent"},
		{map[string]string{"natural": "strait"}, "bay"},
		{map[string]string{"natural": "peninsula"}, "cape"},
		{map[string]string{"natural": "valley"}, "valley"},
		{map[string]string{"natural": "mountain_range"}, "range"},
		{map[string]string{"boundary": "national_park", "tourism": "attraction"}, "park"},
		{map[string]string{"boundary": "protected_area", "leisure": "nature_reserve"}, "park"},
		{map[string]string{"boundary": "protected_area", "tourism": "hotel"}, "poi"},
		{map[string]string{"natural": "tree"}, ""},
		{map[string]string{"barrier": "gate"}, ""},
	}
	for _, c := range cases {
		if got := classify(c.tags); got != c.want {
			t.Errorf("classify(%v) = %q, want %q", c.tags, got, c.want)
		}
	}
}

func TestLocalizedNames(t *testing.T) {
	tags := map[string]string{
		"name":                    "東京都",
		"name:en":                 "Tokyo",
		"name:de":                 "Tokio",
		"name:ja":                 "東京都",  // == primary, kept in map but not in alt
		"name:zh-Hant":            "東京都",  // script suffix is a valid lang key
		"name:left":               "skip", // OSM side-of-way subkey, not a language
		"name:etymology:wikidata": "Q1490",
		"int_name":                "Tokyo Metropolis",
	}
	names, alt := localizedNames(tags, "東京都")

	want := map[string]string{"en": "Tokyo", "de": "Tokio", "ja": "東京都", "zh-Hant": "東京都"}
	if len(names) != len(want) {
		t.Fatalf("names = %v, want keys %v", names, want)
	}
	for k, v := range want {
		if names[k] != v {
			t.Errorf("names[%q] = %q, want %q", k, names[k], v)
		}
	}
	// alt must carry the searchable foreign forms but not the primary or junk.
	for _, sub := range []string{"Tokyo", "Tokio", "Tokyo Metropolis"} {
		if !strings.Contains(alt, sub) {
			t.Errorf("alt %q missing %q", alt, sub)
		}
	}
	if strings.Contains(alt, "skip") {
		t.Errorf("alt %q leaked a non-language name:* subkey", alt)
	}
}

func TestLocalizeLangOverride(t *testing.T) {
	f := &Feature{Name: "東京都", Names: map[string]string{"en": "Tokyo", "de": "Tokio"}}
	localize(f, "de")
	if f.Name != "Tokio" {
		t.Fatalf("localize de = %q, want Tokio", f.Name)
	}
	localize(f, "fr") // missing → unchanged
	if f.Name != "Tokio" {
		t.Fatalf("missing lang changed name to %q", f.Name)
	}
}

func TestImportanceOrdering(t *testing.T) {
	if importance("city", 400000) <= importance("village", 0) {
		t.Fatal("a big city must outrank a plain village")
	}
	if importance("street", 0) <= 0 {
		t.Fatal("street importance must be positive")
	}
}

func TestNodeFeatureNeedsNameAndType(t *testing.T) {
	n := &osm.Node{Lat: 47.37, Lon: 8.54, Tags: osm.Tags{
		{Key: "place", Value: "city"}, {Key: "name", Value: "Zürich"},
		{Key: "population", Value: "400000"}, {Key: "wikidata", Value: "Q72"},
	}}
	f, ok := nodeFeature(n)
	if !ok || f.Type != "city" || f.Name != "Zürich" {
		t.Fatalf("nodeFeature = %+v, ok=%v", f, ok)
	}

	// No name → skipped.
	n2 := &osm.Node{Lat: 1, Lon: 1, Tags: osm.Tags{{Key: "place", Value: "city"}}}
	if _, ok := nodeFeature(n2); ok {
		t.Fatal("unnamed node must be skipped")
	}
}

func TestWayFeatureCentroid(t *testing.T) {
	w := &osm.Way{
		Tags: osm.Tags{{Key: "highway", Value: "residential"}, {Key: "name", Value: "Bahnhofstrasse"}},
		Nodes: osm.WayNodes{
			{Lat: 47.0, Lon: 8.0}, {Lat: 47.2, Lon: 8.4},
		},
	}
	f, ok := wayFeature(w)
	if !ok {
		t.Fatal("expected street feature")
	}
	if f.Type != "street" || f.Name != "Bahnhofstrasse" {
		t.Fatalf("got %+v", f)
	}
	if f.Lat < 47.0 || f.Lat > 47.2 {
		t.Fatalf("centroid lat %v not between node lats", f.Lat)
	}
}

// Big lakes are multipolygon relations: the feature sits at the mean of the
// outer ways' nodes; inner rings, rivers and non-multipolygons are ignored.
func TestRelationFeature(t *testing.T) {
	g := relGeom{
		ways: map[osm.WayID]waySum{
			1: {lat: 47.2 + 47.3, lon: 8.6 + 8.7, n: 2},
			2: {lat: 47.4, lon: 8.5, n: 1},
			3: {lat: 10, lon: 10, n: 1}, // inner: an island in the lake
		},
		nodes: map[osm.NodeID]relNode{
			7: {lat: 47.26, lon: 8.6, name: "Horgen", seen: true}, // indexed town
			8: {lat: 47.0, lon: 8.0, seen: true},                  // unindexed label
		},
	}
	members := osm.Members{
		{Type: osm.TypeWay, Ref: 1, Role: "outer"},
		{Type: osm.TypeWay, Ref: 2, Role: ""},
		{Type: osm.TypeWay, Ref: 3, Role: "inner"},
	}
	rel := func(members osm.Members, kv ...string) *osm.Relation {
		r := &osm.Relation{ID: 332617, Members: members}
		for i := 0; i < len(kv); i += 2 {
			r.Tags = append(r.Tags, osm.Tag{Key: kv[i], Value: kv[i+1]})
		}
		return r
	}
	lake := rel(members, "type", "multipolygon", "natural", "water", "name", "Zürichsee", "name:en", "Lake Zurich", "wikidata", "Q14407")
	f, why := relationFeature(lake, g, nil)
	if why != "" || f.Type != "water" || f.OSM != "r332617" || f.Names["en"] != "Lake Zurich" || f.Wikidata != "Q14407" {
		t.Fatalf("lake = %+v why=%q", f, why)
	}
	if math.Abs(f.Lat-47.3) > 1e-9 || math.Abs(f.Lon-8.6) > 1e-9 {
		t.Fatalf("lake centroid = %v,%v, want 47.3,8.6", f.Lat, f.Lon)
	}

	admin := append(osm.Members{{Type: osm.TypeNode, Ref: 7, Role: "admin_centre"}}, members...)
	for name, tc := range map[string]struct {
		r    *osm.Relation
		typ  string // "" = skipped
		lat  float64
		near bool // a same-named settlement sits next to the placement
	}{
		"river":                 {r: rel(members, "type", "waterway", "waterway", "river", "name", "Rhein"), typ: "river", lat: 47.3},
		"campus":                {r: rel(members, "type", "multipolygon", "amenity", "university", "name", "ETH"), typ: "poi", lat: 47.3},
		"airport code":          {r: rel(members, "type", "multipolygon", "aeroway", "aerodrome", "name", "Flughafen Zürich", "iata", "ZRH"), typ: "poi", lat: 47.3},
		"national park":         {r: rel(members, "type", "boundary", "boundary", "national_park", "name", "Parc Naziunal"), typ: "park", lat: 47.3},
		"district":              {r: rel(admin, "type", "boundary", "boundary", "administrative", "admin_level", "6", "name", "Bezirk Horgen"), typ: "county", lat: 47.26},
		"commune = town":        {r: rel(admin, "type", "boundary", "boundary", "administrative", "admin_level", "8", "name", "Horgen")},
		"commune by grid":       {r: rel(members, "type", "boundary", "boundary", "administrative", "admin_level", "8", "name", "Horgen"), near: true},
		"labelled state":        {r: rel(osm.Members{{Type: osm.TypeNode, Ref: 7, Role: "label"}}, "type", "boundary", "boundary", "administrative", "admin_level", "4", "name", "Zürich")},
		"unindexed label":       {r: rel(osm.Members{{Type: osm.TypeNode, Ref: 8, Role: "label"}}, "type", "boundary", "boundary", "administrative", "admin_level", "6", "name", "Orange County"), typ: "county", lat: 47.0},
		"state off its capital": {r: rel(admin, "type", "boundary", "boundary", "administrative", "admin_level", "4", "name", "Bayern"), typ: "state", lat: 47.3},
		"range as boundary":     {r: rel(members, "type", "boundary", "boundary", "region", "natural", "mountain_range", "name", "Alps"), typ: "range", lat: 47.3},
		"sea with label node":   {r: rel(osm.Members{{Type: osm.TypeNode, Ref: 7, Role: "label"}}, "type", "boundary", "boundary", "place", "place", "sea", "name", "North Sea")},
		"name:en only":          {r: rel(members, "type", "multipolygon", "natural", "bay", "name:en", "Hudson Bay"), typ: "bay", lat: 47.3},
		"country":               {r: rel(members, "type", "boundary", "boundary", "administrative", "admin_level", "2", "name", "Schweiz")},
		"riverbank":             {r: rel(members, "type", "multipolygon", "natural", "water", "water", "river", "name", "Rhein")},
		"city polygon":          {r: rel(members, "type", "multipolygon", "place", "city", "name", "X")},
		"unnamed":               {r: rel(members, "type", "multipolygon", "natural", "water")},
		"no geometry":           {r: rel(osm.Members{{Type: osm.TypeRelation, Ref: 9}}, "type", "waterway", "waterway", "river", "name", "Nile")},
	} {
		f, why := relationFeature(tc.r, g, func(string, string, float64, float64) bool { return tc.near })
		if (why == "") != (tc.typ != "") || f.Type != tc.typ || (tc.typ != "" && math.Abs(f.Lat-tc.lat) > 1e-9) {
			t.Errorf("%s: got type %q lat %v why %q, want type %q lat %v", name, f.Type, f.Lat, why, tc.typ, tc.lat)
		}
		if name == "airport code" && (f.Names["iata"] != "ZRH" || f.Alt != "ZRH") {
			t.Errorf("airport code not searchable: names=%v alt=%q", f.Names, f.Alt)
		}
	}
}

func TestPostcodesAndGridHas(t *testing.T) {
	p := postcodes{}
	p.add(map[string]string{"addr:postcode": " sw1a 1aa "}, 51.50, -0.14)
	p.add(map[string]string{"addr:postcode": "SW1A 1AA"}, 51.52, -0.12)
	p.add(map[string]string{"addr:postcode": "8001;8002"}, 47, 8)
	p.add(map[string]string{}, 47, 8)
	s := p[postcodeKey{"SW1A 1AA", -1, 51}]
	if len(p) != 1 || s.n != 2 || math.Abs(s.lat/2-51.51) > 1e-9 {
		t.Fatalf("postcodes = %+v", p)
	}
	p.add(map[string]string{"addr:postcode": "3920"}, 45.99, 7.7) // one area across lat 46
	p.add(map[string]string{"addr:postcode": "3920"}, 46.03, 7.7)
	p.add(map[string]string{"addr:postcode": "3920"}, 40, -70) // same code, another country
	if m := p.merged(); len(p) != 4 || len(m) != 3 || m[postcodeKey{"3920", 7, 45}].n != 2 {
		t.Fatalf("merged = %+v", m)
	}
	g := newPlaceGrid(0.1)
	g.add("St. Gallen", 47.42, 9.37, true)
	if !g.has("st gallen", 47.6, 9.6) || g.has("st gallen", 47.9, 9.37) || g.has("Gossau", 47.42, 9.37) {
		t.Fatal("grid.has: want same folded name within three cells only")
	}
}

func TestOwnWikidata(t *testing.T) {
	for _, c := range []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"office": "company", "wikidata": "Q190464"}, ""},
		{map[string]string{"office": "government", "wikidata": "Q1"}, "Q1"},
		{map[string]string{"office": "company", "tourism": "attraction", "wikidata": "Q2"}, "Q2"},
		{map[string]string{"amenity": "bank", "wikidata": "Q3"}, "Q3"},
	} {
		if got := ownWikidata(c.tags); got != c.want {
			t.Errorf("%v: got %q, want %q", c.tags, got, c.want)
		}
	}
}
