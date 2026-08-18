package main

import (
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
		{map[string]string{"place": "sea"}, ""}, // oceans/seas not indexed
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
